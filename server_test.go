package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func newTestAPIServer(t *testing.T, fallbackUserIDs []string, fixedNow time.Time) (*apiServer, *historyStore) {
	t.Helper()

	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}
	cfg := &Config{
		BotToken:       "secret-token",
		ChannelID:      "123456789012345678",
		TrackedUserIDs: fallbackUserIDs,
		StarterPrompt:  defaultStarterPrompt,
		Timezone:       "America/New_York",
		Location:       location,
	}

	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := openHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("openHistoryStore() error = %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})

	api := newAPIServer(cfg, store, &discordgo.Session{}, func() time.Time { return fixedNow }, nil, nil)
	return api, store
}

func decodeJSONResponse(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()

	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("json.Unmarshal(%q) error = %v", rec.Body.String(), err)
	}
}

func TestHTTPCreateThread(t *testing.T) {
	originalListActive := listActiveThreadsFn
	originalCreateThread := createThreadFn
	originalSendMessage := sendChannelMessageFn
	t.Cleanup(func() {
		listActiveThreadsFn = originalListActive
		createThreadFn = originalCreateThread
		sendChannelMessageFn = originalSendMessage
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)

	t.Run("creates thread when missing", func(t *testing.T) {
		api, _ := newTestAPIServer(t, nil, fixedNow)

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		createThreadFn = func(s *discordgo.Session, channelID, name string) (*discordgo.Channel, error) {
			return &discordgo.Channel{ID: "new-thread-id", Name: name}, nil
		}
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			return &discordgo.Message{ID: "starter-msg-id"}, nil
		}

		req := httptest.NewRequest(http.MethodPost, "/threads", nil)
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusCreated, rec.Body.String())
		}
		var got createThreadResult
		decodeJSONResponse(t, rec, &got)
		if !got.Created || got.ThreadID != "new-thread-id" || got.ThreadName != "Apr 18" || got.Date != "2026-04-18" || got.Timezone != "America/New_York" {
			t.Fatalf("got = %+v, want created Apr 18 thread", got)
		}
	})

	t.Run("returns 200 when thread already exists", func(t *testing.T) {
		api, _ := newTestAPIServer(t, nil, fixedNow)

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: "existing-thread-id", Name: "Apr 18"}}, nil
		}
		createThreadFn = func(s *discordgo.Session, channelID, name string) (*discordgo.Channel, error) {
			t.Fatal("createThreadFn() should not be called when thread exists")
			return nil, nil
		}

		req := httptest.NewRequest(http.MethodPost, "/threads", nil)
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var got createThreadResult
		decodeJSONResponse(t, rec, &got)
		if got.Created || got.ThreadID != "existing-thread-id" || got.ThreadName != "Apr 18" {
			t.Fatalf("got = %+v, want existing thread with created=false", got)
		}
	})

	t.Run("returns 502 with thread id on starter prompt partial failure", func(t *testing.T) {
		api, _ := newTestAPIServer(t, nil, fixedNow)

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		createThreadFn = func(s *discordgo.Session, channelID, name string) (*discordgo.Channel, error) {
			return &discordgo.Channel{ID: "partial-thread-id", Name: name}, nil
		}
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			return nil, errors.New("discord 500")
		}

		req := httptest.NewRequest(http.MethodPost, "/threads", nil)
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadGateway)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if !strings.Contains(got.Error, "partial-thread-id") || !strings.Contains(got.Error, "starter prompt") {
			t.Fatalf("error = %q, want partial-thread-id and starter prompt details", got.Error)
		}
	})
}

func TestHTTPCreateThreadSerializesConcurrentRequests(t *testing.T) {
	originalListActive := listActiveThreadsFn
	originalCreateThread := createThreadFn
	originalSendMessage := sendChannelMessageFn
	t.Cleanup(func() {
		listActiveThreadsFn = originalListActive
		createThreadFn = originalCreateThread
		sendChannelMessageFn = originalSendMessage
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, _ := newTestAPIServer(t, nil, fixedNow)
	handler := api.routes()

	var created atomic.Bool
	var createCount atomic.Int32
	inCreate := make(chan struct{})
	releaseCreate := make(chan struct{})

	listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
		if created.Load() {
			return []*discordgo.Channel{{ID: "thread-1", Name: "Apr 18"}}, nil
		}
		return nil, nil
	}
	createThreadFn = func(s *discordgo.Session, channelID, name string) (*discordgo.Channel, error) {
		createCount.Add(1)
		close(inCreate)
		<-releaseCreate
		created.Store(true)
		return &discordgo.Channel{ID: "thread-1", Name: name}, nil
	}
	sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
		return &discordgo.Message{ID: "starter-1"}, nil
	}

	var wg sync.WaitGroup
	rec1 := httptest.NewRecorder()
	rec2 := httptest.NewRecorder()

	wg.Add(1)
	go func() {
		defer wg.Done()
		handler.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/threads", nil))
	}()

	<-inCreate

	wg.Add(1)
	go func() {
		defer wg.Done()
		handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/threads", nil))
	}()

	time.Sleep(20 * time.Millisecond)
	close(releaseCreate)
	wg.Wait()

	if createCount.Load() != 1 {
		t.Fatalf("createThreadFn call count = %d, want 1", createCount.Load())
	}
	if rec1.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want %d", rec1.Code, http.StatusCreated)
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("second status = %d, want %d", rec2.Code, http.StatusOK)
	}
}

func TestHTTPSendReminders(t *testing.T) {
	originalListActive := listActiveThreadsFn
	originalMessagesInChannel := messagesInChannelFn
	originalCurrentUser := currentUserFn
	originalSendMessage := sendChannelMessageFn
	t.Cleanup(func() {
		listActiveThreadsFn = originalListActive
		messagesInChannelFn = originalMessagesInChannel
		currentUserFn = originalCurrentUser
		sendChannelMessageFn = originalSendMessage
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)

	t.Run("returns 404 when today thread missing", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reminders", nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})

	t.Run("returns 201 when reminder sent", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789", "345678901234567890"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: "thread-id", Name: "Apr 18"}}, nil
		}
		messagesInChannelFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Message, error) {
			return []*discordgo.Message{
				{Author: &discordgo.User{ID: "234567890123456789"}, Content: "Wordle 123 4/6"},
			}, nil
		}
		currentUserFn = func(s *discordgo.Session) (*discordgo.User, error) {
			return &discordgo.User{ID: "bot-id"}, nil
		}
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			return &discordgo.Message{ID: "reminder-msg-id"}, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reminders", nil))

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusCreated, rec.Body.String())
		}
		var got sendRemindersResult
		decodeJSONResponse(t, rec, &got)
		if got.Action != reminderActionSent || got.MessageID != "reminder-msg-id" || !sameStrings(got.Missing, []string{"345678901234567890"}) {
			t.Fatalf("got = %+v, want sent reminder result", got)
		}
	})

	t.Run("returns 200 skipped_complete when all submitted", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: "thread-id", Name: "Apr 18"}}, nil
		}
		messagesInChannelFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Message, error) {
			return []*discordgo.Message{
				{Author: &discordgo.User{ID: "234567890123456789"}, Content: "Wordle 123 4/6"},
			}, nil
		}
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			t.Fatal("sendChannelMessageFn() should not be called")
			return nil, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reminders", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var got sendRemindersResult
		decodeJSONResponse(t, rec, &got)
		if got.Action != reminderActionSkippedComplete {
			t.Fatalf("action = %q, want %q", got.Action, reminderActionSkippedComplete)
		}
	})

	t.Run("returns 200 skipped_already_reminded on duplicate", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: "thread-id", Name: "Apr 18"}}, nil
		}
		messagesInChannelFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Message, error) {
			return []*discordgo.Message{
				{
					Author:    &discordgo.User{ID: "bot-id"},
					Content:   "Reminder: <@234567890123456789> still needs to post today's Wordle or Scoredle.",
					Timestamp: time.Date(2026, time.April, 18, 16, 0, 0, 0, time.UTC),
				},
			}, nil
		}
		currentUserFn = func(s *discordgo.Session) (*discordgo.User, error) {
			return &discordgo.User{ID: "bot-id"}, nil
		}
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			t.Fatal("sendChannelMessageFn() should not be called")
			return nil, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reminders", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var got sendRemindersResult
		decodeJSONResponse(t, rec, &got)
		if got.Action != reminderActionSkippedAlreadyReminded {
			t.Fatalf("action = %q, want %q", got.Action, reminderActionSkippedAlreadyReminded)
		}
	})
}

func TestHTTPScanHistory(t *testing.T) {
	originalListActive := listActiveThreadsFn
	originalListArchived := listArchivedThreadsFn
	originalMessagesInChannel := messagesInChannelFn
	originalCurrentUser := currentUserFn
	t.Cleanup(func() {
		listActiveThreadsFn = originalListActive
		listArchivedThreadsFn = originalListArchived
		messagesInChannelFn = originalMessagesInChannel
		currentUserFn = originalCurrentUser
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)

	t.Run("rejects invalid date with 400", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-02-30", nil))

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("returns 404 when no thread matches", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		listArchivedThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})

	t.Run("returns 409 when multiple threads match", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		firstID := discordSnowflakeID(time.Date(2026, time.April, 18, 16, 0, 0, 0, time.UTC))
		secondID := strconv.FormatInt(mustParseInt64(t, firstID)+1, 10)

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: firstID, Name: "Apr 18"}}, nil
		}
		listArchivedThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: secondID, Name: "Apr 18"}}, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusConflict)
		}
	})

	t.Run("returns 502 on discord failure", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, errors.New("discord unavailable")
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadGateway)
		}
	})

	t.Run("scans and persists history", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789", "345678901234567890"}, fixedNow)
		threadID := discordSnowflakeID(time.Date(2026, time.April, 18, 16, 0, 0, 0, time.UTC))
		submittedAt := time.Date(2026, time.April, 18, 12, 15, 0, 0, time.UTC)
		remindedAt := time.Date(2026, time.April, 18, 15, 0, 0, 0, time.UTC)

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		listArchivedThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: threadID, Name: "Apr 18"}}, nil
		}
		messagesInChannelFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Message, error) {
			return []*discordgo.Message{
				{Author: &discordgo.User{ID: "234567890123456789"}, Content: "Wordle 123 3/6", Timestamp: submittedAt},
				{Author: &discordgo.User{ID: "bot-id"}, Content: "Reminder: <@345678901234567890> still needs to post.", Timestamp: remindedAt},
			}, nil
		}
		currentUserFn = func(s *discordgo.Session) (*discordgo.User, error) {
			return &discordgo.User{ID: "bot-id"}, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		var got scanHistoryResult
		decodeJSONResponse(t, rec, &got)
		if got.Date != "2026-04-18" || got.ThreadID != threadID || got.ThreadSource != "archived" || got.SubmissionRows != 2 || !got.ReminderPresent || got.RemindedAt == nil || *got.RemindedAt != remindedAt.Format(time.RFC3339) {
			t.Fatalf("got = %+v, want persisted scan result", got)
		}
	})
}

func TestHTTPStatsAndReports(t *testing.T) {
	originalSendMessage := sendChannelMessageFn
	t.Cleanup(func() {
		sendChannelMessageFn = originalSendMessage
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, store := newTestAPIServer(t, nil, fixedNow)

	if err := store.addUser(context.Background(), "234567890123456789", "Alice"); err != nil {
		t.Fatalf("addUser() error = %v", err)
	}
	day := time.Date(2026, time.April, 18, 0, 0, 0, 0, time.UTC)
	submittedAt := time.Date(2026, time.April, 18, 12, 0, 0, 0, time.UTC)
	if err := store.writeScanHistory(context.Background(), []historySubmissionRecord{{
		ThreadDate:  day,
		UserID:      "234567890123456789",
		Guesses:     3,
		SubmittedAt: &submittedAt,
		Source:      "tracked-submission",
	}}, historyReminderRecord{ThreadDate: day}); err != nil {
		t.Fatalf("writeScanHistory() error = %v", err)
	}

	t.Run("GET /stats validates query parameters", func(t *testing.T) {
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stats?period=quarterly&date=2026-04-18", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("GET /stats returns structured stats and rendered table", func(t *testing.T) {
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stats?period=daily&date=2026-04-18", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		var got statsReportResult
		decodeJSONResponse(t, rec, &got)
		if got.Period != "daily" || got.Date != "2026-04-18" || got.StartDate != "2026-04-18" || got.EndDate != "2026-04-19" {
			t.Fatalf("got bounds = %+v", got)
		}
		if len(got.Users) != 1 || got.Users[0].DisplayName != "Alice" || got.Users[0].Best == nil || *got.Users[0].Best != 3 {
			t.Fatalf("got users = %+v", got.Users)
		}
		if !strings.Contains(got.Table, "Daily report for 2026-04-18 (America/New_York)") || !strings.Contains(got.Table, "Alice") {
			t.Fatalf("table = %q, want formatted report table", got.Table)
		}
	})

	t.Run("POST /stats/reports rejects strict JSON violations and oversized body", func(t *testing.T) {
		cases := []struct {
			name       string
			body       string
			wantStatus int
		}{
			{name: "unknown field", body: `{"period":"daily","date":"2026-04-18","extra":1}`, wantStatus: http.StatusBadRequest},
			{name: "trailing object", body: `{"period":"daily","date":"2026-04-18"}{}`, wantStatus: http.StatusBadRequest},
			{name: "empty body", body: ``, wantStatus: http.StatusBadRequest},
			{name: "oversized body", body: `{"period":"` + strings.Repeat("a", int(maxJSONBodyBytes)+16) + `","date":"2026-04-18"}`, wantStatus: http.StatusRequestEntityTooLarge},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/stats/reports", strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				api.routes().ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
				}
			})
		}
	})

	t.Run("POST /stats/reports posts to discord and returns 201", func(t *testing.T) {
		var postedChannel, postedContent string
		sendChannelMessageFn = func(s *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
			postedChannel = channelID
			postedContent = content
			return &discordgo.Message{ID: "report-msg-id"}, nil
		}

		req := httptest.NewRequest(http.MethodPost, "/stats/reports", strings.NewReader(`{"period":"daily","date":"2026-04-18"}`))
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusCreated, rec.Body.String())
		}
		var got postStatsReportResult
		decodeJSONResponse(t, rec, &got)
		if got.ChannelID != "123456789012345678" || got.MessageID != "report-msg-id" {
			t.Fatalf("got = %+v, want posted channel and message ID", got)
		}
		if postedChannel != "123456789012345678" || postedContent != got.Table {
			t.Fatalf("posted = (%q, %q), want channel and table match", postedChannel, postedContent)
		}
	})
}

func TestHTTPUsersLifecycle(t *testing.T) {
	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
	handler := api.routes()

	// Empty DB reports fallback explicitly without merging into users list.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/users", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /users status = %d, want %d", rec.Code, http.StatusOK)
	}
	var listResp listUsersResponse
	decodeJSONResponse(t, rec, &listResp)
	if len(listResp.Users) != 0 || !listResp.UsingFallback || !sameStrings(listResp.FallbackUserIDs, []string{"234567890123456789"}) {
		t.Fatalf("initial GET /users = %+v", listResp)
	}

	// Reject invalid ID and empty display_name.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/users/not-a-snowflake", strings.NewReader(`{"display_name":"Alice"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid id status = %d, want %d", rec.Code, http.StatusBadRequest)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/users/234567890123456789", strings.NewReader(`{"display_name":"   "}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT blank display_name status = %d, want %d", rec.Code, http.StatusBadRequest)
	}

	// Upsert user present in config fallback + another user not in fallback.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/users/234567890123456789", strings.NewReader(`{"display_name":"Alice"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT user 1 status = %d, want %d", rec.Code, http.StatusOK)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/users/234567890123456789", strings.NewReader(`{"display_name":"Alice Updated"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT user 1 update status = %d, want %d", rec.Code, http.StatusOK)
	}
	var putResp userResponse
	decodeJSONResponse(t, rec, &putResp)
	if putResp.UserID != "234567890123456789" || putResp.DisplayName != "Alice Updated" {
		t.Fatalf("PUT update resp = %+v", putResp)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/users/345678901234567890", strings.NewReader(`{"display_name":"Bob"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT user 2 status = %d, want %d", rec.Code, http.StatusOK)
	}

	// List users now shows DB users and using_fallback=false.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/users", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /users status = %d, want %d", rec.Code, http.StatusOK)
	}
	decodeJSONResponse(t, rec, &listResp)
	if listResp.UsingFallback || len(listResp.Users) != 2 || listResp.Users[0].DisplayName != "Alice Updated" || listResp.Users[1].DisplayName != "Bob" {
		t.Fatalf("GET /users after upsert = %+v", listResp)
	}

	// Delete user in config fallback returns warning.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/users/234567890123456789", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE user 1 status = %d, want %d", rec.Code, http.StatusOK)
	}
	var delResp deleteUserResponse
	decodeJSONResponse(t, rec, &delResp)
	if delResp.UserID != "234567890123456789" || len(delResp.Warnings) != 1 || !strings.Contains(delResp.Warnings[0], "tracked_user_ids") {
		t.Fatalf("DELETE user 1 resp = %+v, want fallback warning", delResp)
	}

	// Deleting again returns 404.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/users/234567890123456789", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("second DELETE status = %d, want %d", rec.Code, http.StatusNotFound)
	}

	// Delete user not in config fallback returns empty warnings.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/users/345678901234567890", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE user 2 status = %d, want %d", rec.Code, http.StatusOK)
	}
	decodeJSONResponse(t, rec, &delResp)
	if len(delResp.Warnings) != 0 {
		t.Fatalf("DELETE user 2 warnings = %v, want empty", delResp.Warnings)
	}
}

func TestHTTPHealthAndReadiness(t *testing.T) {
	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, store := newTestAPIServer(t, nil, fixedNow)
	handler := api.routes()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d, want %d", rec.Code, http.StatusOK)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz status = %d, want %d", rec.Code, http.StatusOK)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close() error = %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz after close status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestHTTPUnknownRouteAndMethodNotAllowedReturnJSONEnvelope(t *testing.T) {
	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, _ := newTestAPIServer(t, nil, fixedNow)
	handler := api.routes()

	t.Run("unknown route returns JSON 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if got.Error != "not found" {
			t.Fatalf("error = %q, want %q", got.Error, "not found")
		}
	})

	t.Run("unsupported method returns JSON 405 with Allow header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/threads", nil))

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow = %q, want %q", allow, http.MethodPost)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if got.Error != "method not allowed" {
			t.Fatalf("error = %q, want %q", got.Error, "method not allowed")
		}
	})

	t.Run("unsupported method on wildcard route returns JSON 405 with Allow header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/users/234567890123456789", nil))

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
		allow := rec.Header().Get("Allow")
		if !strings.Contains(allow, http.MethodPut) || !strings.Contains(allow, http.MethodDelete) {
			t.Fatalf("Allow = %q, want PUT and DELETE", allow)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if got.Error != "method not allowed" {
			t.Fatalf("error = %q, want %q", got.Error, "method not allowed")
		}
	})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestRunServeLifecycleAndStartupValidation(t *testing.T) {
	configPath := writeTempConfig(t, `{
  "bot_token": "secret-token",
  "channel_id": "123456789012345678",
  "tracked_user_ids": ["234567890123456789"],
  "timezone": "America/New_York"
}`)
	dbPath := filepath.Join(t.TempDir(), "history.db")

	t.Run("rejects blank addr with exitConfigError", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"discord-wordle-bot", serveCommand, "--config", configPath, "--db-path", dbPath, "--addr", "   "}, &stdout, &stderr, time.Now)
		if code != exitConfigError {
			t.Fatalf("exitCode = %d, want %d", code, exitConfigError)
		}
	})

	t.Run("help includes serve command", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"discord-wordle-bot", "help"}, &stdout, &stderr, time.Now)
		if code != exitSuccess {
			t.Fatalf("exitCode = %d, want %d", code, exitSuccess)
		}
		if !strings.Contains(stdout.String(), serveCommand) {
			t.Fatalf("help output = %q, want %q", stdout.String(), serveCommand)
		}
	})

	t.Run("starts server, sets discord timeout, and shuts down cleanly on context cancel", func(t *testing.T) {
		originalNewDiscordSession := newDiscordSession
		t.Cleanup(func() {
			newDiscordSession = originalNewDiscordSession
		})

		var createdSession *discordgo.Session
		newDiscordSession = func(botToken string) (*discordgo.Session, error) {
			createdSession = &discordgo.Session{}
			return createdSession, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		var stdout, stderr lockedBuffer
		done := make(chan int, 1)

		go func() {
			done <- runServeWithContext(ctx, configPath, dbPath, "127.0.0.1:0", &stdout, &stderr, time.Now)
		}()

		var listenAddr string
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			out := stdout.String()
			if idx := strings.Index(out, "HTTP server listening on "); idx != -1 {
				rest := out[idx+len("HTTP server listening on "):]
				if spaceIdx := strings.IndexByte(rest, ' '); spaceIdx != -1 {
					listenAddr = rest[:spaceIdx]
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		if listenAddr == "" {
			cancel()
			t.Fatalf("server did not log listen address (stdout=%q stderr=%q)", stdout.String(), stderr.String())
		}

		if createdSession == nil || createdSession.Client == nil || createdSession.Client.Timeout != defaultDiscordHTTPTimeout {
			cancel()
			t.Fatalf("discord session HTTP timeout not configured: %+v", createdSession)
		}

		resp, err := http.Get("http://" + listenAddr + "/healthz")
		if err != nil {
			cancel()
			t.Fatalf("GET /healthz error = %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			cancel()
			t.Fatalf("GET /healthz status = %d, want %d", resp.StatusCode, http.StatusOK)
		}

		cancel()
		code := <-done
		if code != exitSuccess {
			t.Fatalf("runServeWithContext() exitCode = %d, want %d (stderr=%q)", code, exitSuccess, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestHTTPScanHistoryStopsPaginationOnRequestTimeout(t *testing.T) {
	originalListActive := listActiveThreadsFn
	originalListArchived := listArchivedThreadsFn
	originalArchivedPage := archivedThreadsPageFn
	originalMessagesInChannel := messagesInChannelFn
	originalMessagesPage := channelMessagesPageFn
	originalCurrentUser := currentUserFn
	t.Cleanup(func() {
		listActiveThreadsFn = originalListActive
		listArchivedThreadsFn = originalListArchived
		archivedThreadsPageFn = originalArchivedPage
		messagesInChannelFn = originalMessagesInChannel
		channelMessagesPageFn = originalMessagesPage
		currentUserFn = originalCurrentUser
	})

	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)

	t.Run("stops archived thread pagination after deadline", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		api.requestTimeout = 35 * time.Millisecond

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		listArchivedThreadsFn = nil
		messagesInChannelFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Message, error) {
			t.Fatal("messagesInChannelFn() should not be called after timeout")
			return nil, nil
		}

		var pageCalls atomic.Int32
		archivedThreadsPageFn = func(s *discordgo.Session, channelID string, before *time.Time, limit int) (*discordgo.ThreadsList, error) {
			page := pageCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			ts := time.Date(2026, time.April, 18, 12, 0, 0, 0, time.UTC).Add(-time.Duration(page) * time.Hour)
			return &discordgo.ThreadsList{
				Threads: []*discordgo.Channel{
					{
						ID:             discordSnowflakeID(ts),
						Name:           "Apr 17",
						ThreadMetadata: &discordgo.ThreadMetadata{ArchiveTimestamp: ts},
					},
				},
				HasMore: true,
			}, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusGatewayTimeout, rec.Body.String())
		}
		if pageCalls.Load() > 3 {
			t.Fatalf("archivedThreadsPageFn calls = %d, expected pagination to stop at deadline", pageCalls.Load())
		}
	})

	t.Run("stops message pagination after deadline without writing sqlite", func(t *testing.T) {
		api, store := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		api.requestTimeout = 35 * time.Millisecond
		threadID := discordSnowflakeID(time.Date(2026, time.April, 18, 16, 0, 0, 0, time.UTC))

		listActiveThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return []*discordgo.Channel{{ID: threadID, Name: "Apr 18"}}, nil
		}
		listArchivedThreadsFn = func(s *discordgo.Session, channelID string) ([]*discordgo.Channel, error) {
			return nil, nil
		}
		messagesInChannelFn = nil
		currentUserFn = func(s *discordgo.Session) (*discordgo.User, error) {
			t.Fatal("currentUserFn() should not be called after timeout")
			return nil, nil
		}

		var pageCalls atomic.Int32
		channelMessagesPageFn = func(s *discordgo.Session, channelID string, limit int, beforeID string) ([]*discordgo.Message, error) {
			pageCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			page := make([]*discordgo.Message, 100)
			for i := range page {
				page[i] = &discordgo.Message{ID: strconv.Itoa(i + 1)}
			}
			return page, nil
		}

		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))

		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusGatewayTimeout, rec.Body.String())
		}
		if pageCalls.Load() > 3 {
			t.Fatalf("channelMessagesPageFn calls = %d, expected pagination to stop at deadline", pageCalls.Load())
		}

		var count int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM submissions`).Scan(&count); err != nil {
			t.Fatalf("QueryRow() error = %v", err)
		}
		if count != 0 {
			t.Fatalf("submissions count = %d, want 0 after timeout", count)
		}
	})

	t.Run("cancels in-flight discord HTTP call on request timeout", func(t *testing.T) {
		api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
		api.requestTimeout = 30 * time.Millisecond

		dg, err := discordgo.New("Bot secret-token")
		if err != nil {
			t.Fatalf("discordgo.New() error = %v", err)
		}
		dg.Client = &http.Client{
			Timeout: 5 * time.Second,
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}
		api.dg = dg
		listActiveThreadsFn = listActiveThreads

		start := time.Now()
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/history/2026-04-18", nil))
		elapsed := time.Since(start)

		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status = %d, want %d (body=%q)", rec.Code, http.StatusGatewayTimeout, rec.Body.String())
		}
		if elapsed >= time.Second {
			t.Fatalf("elapsed = %v, expected in-flight Discord HTTP call to abort at request timeout", elapsed)
		}
	})
}
