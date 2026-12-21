package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/treedy/discord-wordle-bot/internal/mockdiscord"
)

const (
	integrationBotToken  = "integration-bot-token"
	integrationBotUserID = "900000000000000099"
	integrationChannelID = "200000000000000001"
	integrationTimezone  = "America/New_York"
)

func writeIntegrationConfig(t *testing.T, dir, botToken, channelID string, fallbackUsers []string) string {
	t.Helper()
	cfg := map[string]any{
		"bot_token":        botToken,
		"channel_id":       channelID,
		"starter_prompt":   "Post your Wordle score!",
		"tracked_user_ids": fallbackUsers,
		"timezone":         integrationTimezone,
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func newIntegrationMock(t *testing.T, clock func() time.Time) (*mockdiscord.Server, *httptest.Server) {
	t.Helper()
	srv, ts := mockdiscord.NewTestServer(t,
		mockdiscord.WithBotToken(integrationBotToken),
		mockdiscord.WithBotUser(&discordgo.User{
			ID:       integrationBotUserID,
			Username: "wordle-bot",
			Bot:      true,
		}),
		mockdiscord.WithClock(clock),
	)
	srv.AddChannel(integrationChannelID, "wordle")
	return srv, ts
}

func newIntegrationAPIServer(t *testing.T, mockURL string, clock func() time.Time) (*apiServer, *httptest.Server, *historyStore) {
	t.Helper()
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	cfg := &Config{
		BotToken:       integrationBotToken,
		ChannelID:      integrationChannelID,
		StarterPrompt:  "Post your Wordle score!",
		TrackedUserIDs: []string{"111111111111111111"},
		Timezone:       integrationTimezone,
		Location:       loc,
	}
	t.Setenv(discordAPIBaseURLEnv, mockURL)
	dg, err := defaultNewDiscordSession(cfg.BotToken)
	if err != nil {
		t.Fatalf("defaultNewDiscordSession: %v", err)
	}
	configureDiscordSessionTimeout(dg, 5*time.Second)

	dbPath := filepath.Join(t.TempDir(), "wordle_history.db")
	store, err := openHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("openHistoryStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	api := newAPIServer(cfg, store, dg, clock, nil, nil)
	ts := httptest.NewServer(api.routes())
	t.Cleanup(ts.Close)
	return api, ts, store
}

func TestIntegrationCLIFullDailyLifecycle(t *testing.T) {
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	currentTime := time.Date(2026, time.April, 18, 9, 0, 0, 0, loc)
	clock := func() time.Time { return currentTime }

	mockSrv, mockTS := newIntegrationMock(t, clock)
	t.Setenv(discordAPIBaseURLEnv, mockTS.URL)

	tmpDir := t.TempDir()
	cfgPath := writeIntegrationConfig(t, tmpDir, integrationBotToken, integrationChannelID, nil)
	dbPath := filepath.Join(tmpDir, "wordle_history.db")

	runCmd := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLI(append([]string{"discord-wordle-bot"}, args...), &stdout, &stderr, clock)
		return code, stdout.String(), stderr.String()
	}

	// 1. Add tracked users to SQLite.
	for _, u := range [][2]string{
		{"111111111111111111", "Alice"},
		{"222222222222222222", "Bob"},
		{"333333333333333333", "Carol"},
	} {
		code, _, stderr := runCmd("add-user", "--config", cfgPath, "--db-path", dbPath, "--id", u[0], "--name", u[1])
		if code != exitSuccess {
			t.Fatalf("add-user %s failed (code=%d): %s", u[1], code, stderr)
		}
	}

	// 2. Create today's daily thread (and verify idempotency on second run).
	code, _, stderr := runCmd("create-thread", "--config", cfgPath)
	if code != exitSuccess {
		t.Fatalf("create-thread failed (code=%d): %s", code, stderr)
	}
	code, _, stderr = runCmd("create-thread", "--config", cfgPath)
	if code != exitSuccess {
		t.Fatalf("second create-thread failed (code=%d): %s", code, stderr)
	}

	threads := mockSrv.Threads(integrationChannelID)
	if len(threads) != 1 {
		t.Fatalf("threads count = %d, want 1", len(threads))
	}
	thread := threads[0]
	if thread.Name != "Apr 18" {
		t.Fatalf("thread.Name = %q, want %q", thread.Name, "Apr 18")
	}
	starterMsgs := mockSrv.Messages(thread.ID)
	if len(starterMsgs) != 1 || starterMsgs[0].Content != "Post your Wordle score!" {
		t.Fatalf("unexpected starter messages: %+v", starterMsgs)
	}

	// 3. Seed Alice's valid submission, Bob's reply (must be ignored), and noise.
	aliceMsg, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: thread.ID,
		AuthorID:  "111111111111111111",
		Content:   "Wordle 1,399 3/6\n🟩🟩🟩🟩🟩",
		Timestamp: time.Date(2026, time.April, 18, 10, 0, 0, 0, loc),
	})
	if err != nil {
		t.Fatalf("seed alice msg: %v", err)
	}
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID:        thread.ID,
		AuthorID:         "222222222222222222",
		Content:          "Wordle 1,399 2/6",
		Timestamp:        time.Date(2026, time.April, 18, 10, 15, 0, 0, loc),
		ReplyToMessageID: aliceMsg.ID,
	}); err != nil {
		t.Fatalf("seed bob reply: %v", err)
	}
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: thread.ID,
		AuthorID:  "333333333333333333",
		Content:   "Doing mine later!",
		Timestamp: time.Date(2026, time.April, 18, 10, 30, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed carol noise: %v", err)
	}

	// 4. Send reminders at 18:00; Bob and Carol should be reminded; second run skips duplicate.
	currentTime = time.Date(2026, time.April, 18, 18, 0, 0, 0, loc)
	code, _, stderr = runCmd("send-reminders", "--config", cfgPath, "--db-path", dbPath)
	if code != exitSuccess {
		t.Fatalf("send-reminders failed (code=%d): %s", code, stderr)
	}
	code, _, stderr = runCmd("send-reminders", "--config", cfgPath, "--db-path", dbPath)
	if code != exitSuccess {
		t.Fatalf("duplicate send-reminders failed (code=%d): %s", code, stderr)
	}

	msgsAfterReminder := mockSrv.Messages(thread.ID)
	reminderCount := 0
	var reminderText string
	for _, m := range msgsAfterReminder {
		if m.Author.ID == integrationBotUserID && strings.HasPrefix(m.Content, "Reminder:") {
			reminderCount++
			reminderText = m.Content
		}
	}
	if reminderCount != 1 {
		t.Fatalf("reminder count = %d, want 1", reminderCount)
	}
	wantReminder := "Reminder: <@222222222222222222> and <@333333333333333333> still need to post today's Wordle or Scoredle."
	if reminderText != wantReminder {
		t.Fatalf("reminder = %q, want %q", reminderText, wantReminder)
	}

	// 5. Bob submits after reminder (4/6), Carol misses (X/6).
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: thread.ID,
		AuthorID:  "222222222222222222",
		Content:   "Scoredle 1,399 4/6",
		Timestamp: time.Date(2026, time.April, 18, 19, 0, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed bob submission: %v", err)
	}
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: thread.ID,
		AuthorID:  "333333333333333333",
		Content:   "Wordle 1,399 X/6",
		Timestamp: time.Date(2026, time.April, 18, 19, 30, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed carol miss: %v", err)
	}

	// 6. Scan history into SQLite via real discordgo calls.
	code, stdout, stderr := runCmd("scan-history", "--config", cfgPath, "--date", "2026-04-18", "--db-path", dbPath)
	if code != exitSuccess {
		t.Fatalf("scan-history failed (code=%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "reminder_timestamp_present=true") {
		t.Fatalf("expected reminder_timestamp_present=true in stdout, got: %s", stdout)
	}

	// 7. Report stats to stdout and parent Discord channel.
	code, reportOut, stderr := runCmd("report-stats", "--config", cfgPath, "--period", "daily", "--date", "2026-04-18", "--db-path", dbPath, "--output", "both")
	if code != exitSuccess {
		t.Fatalf("report-stats failed (code=%d): %s", code, stderr)
	}
	for _, wantSubstr := range []string{"Daily report for 2026-04-18", "Alice", "Bob", "Carol", "3.00", "4.00", "7.00"} {
		if !strings.Contains(reportOut, wantSubstr) {
			t.Fatalf("report stdout missing %q:\n%s", wantSubstr, reportOut)
		}
	}
	parentMsgs := mockSrv.Messages(integrationChannelID)
	if len(parentMsgs) != 1 || parentMsgs[0].Content != reportOut {
		t.Fatalf("expected report posted to parent channel; got %d messages", len(parentMsgs))
	}

	// 8. Remove Carol and verify tracked list shrinks while submission history stays in SQLite.
	code, _, stderr = runCmd("remove-user", "--config", cfgPath, "--db-path", dbPath, "--id", "333333333333333333")
	if code != exitSuccess {
		t.Fatalf("remove-user failed (code=%d): %s", code, stderr)
	}
	store, err := openHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("openHistoryStore: %v", err)
	}
	defer store.Close()
	subs, _, err := store.queryPeriodStats(t.Context(), time.Date(2026, time.April, 18, 0, 0, 0, 0, loc), time.Date(2026, time.April, 19, 0, 0, 0, 0, loc))
	if err != nil {
		t.Fatalf("queryPeriodStats: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("retained submission rows = %d, want 3", len(subs))
	}
}

func TestIntegrationHTTPServerFullLifecycle(t *testing.T) {
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	currentTime := time.Date(2026, time.May, 2, 11, 0, 0, 0, loc)
	clock := func() time.Time { return currentTime }

	mockSrv, mockTS := newIntegrationMock(t, clock)
	_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

	doJSON := func(method, path, body string, wantStatus int, out any) {
		t.Helper()
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, apiTS.URL+path, bodyReader)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s status = %d, want %d; body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("decode %s %s response: %v (raw=%s)", method, path, err, string(raw))
			}
		}
	}

	// Health, readiness, and embedded admin UI.
	doJSON(http.MethodGet, "/healthz", "", http.StatusOK, nil)
	doJSON(http.MethodGet, "/readyz", "", http.StatusOK, nil)
	uiResp, err := http.Get(apiTS.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	uiResp.Body.Close()
	if uiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", uiResp.StatusCode)
	}

	// Upsert users.
	doJSON(http.MethodPut, "/users/111111111111111111", `{"display_name":"Alice"}`, http.StatusOK, nil)
	doJSON(http.MethodPut, "/users/222222222222222222", `{"display_name":"Bob"}`, http.StatusOK, nil)

	var usersResp listUsersResponse
	doJSON(http.MethodGet, "/users", "", http.StatusOK, &usersResp)
	if len(usersResp.Users) != 2 || usersResp.UsingFallback {
		t.Fatalf("unexpected users response: %+v", usersResp)
	}

	// Create today's thread (201) then idempotently re-check (200).
	var created createThreadResult
	doJSON(http.MethodPost, "/threads", "", http.StatusCreated, &created)
	if !created.Created || created.ThreadName != "May 2" || created.ThreadID == "" {
		t.Fatalf("unexpected createThreadResult: %+v", created)
	}
	var existing createThreadResult
	doJSON(http.MethodPost, "/threads", "", http.StatusOK, &existing)
	if existing.Created || existing.ThreadID != created.ThreadID {
		t.Fatalf("unexpected idempotent createThreadResult: %+v", existing)
	}

	// Seed Alice's submission, then send reminders -> Bob gets reminded (201), repeat skips (200).
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: created.ThreadID,
		AuthorID:  "111111111111111111",
		Content:   "Wordle 1,413 2/6",
		Timestamp: time.Date(2026, time.May, 2, 11, 30, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed alice: %v", err)
	}

	currentTime = time.Date(2026, time.May, 2, 17, 0, 0, 0, loc)
	var rem1 sendRemindersResult
	doJSON(http.MethodPost, "/reminders", "", http.StatusCreated, &rem1)
	if rem1.Action != reminderActionSent || len(rem1.Missing) != 1 || rem1.Missing[0] != "222222222222222222" {
		t.Fatalf("unexpected reminder 1: %+v", rem1)
	}
	var rem2 sendRemindersResult
	doJSON(http.MethodPost, "/reminders", "", http.StatusOK, &rem2)
	if rem2.Action != reminderActionSkippedAlreadyReminded {
		t.Fatalf("unexpected reminder 2: %+v", rem2)
	}

	// Bob posts after reminder -> scan history -> query stats -> post report to Discord.
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: created.ThreadID,
		AuthorID:  "222222222222222222",
		Content:   "Wordle 1,413 5/6",
		Timestamp: time.Date(2026, time.May, 2, 18, 0, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed bob: %v", err)
	}

	var scanResp scanHistoryResult
	doJSON(http.MethodPut, "/history/2026-05-02", "", http.StatusOK, &scanResp)
	if scanResp.ThreadSource != "active" || !scanResp.ReminderPresent || scanResp.SubmissionRows != 2 {
		t.Fatalf("unexpected scanResp: %+v", scanResp)
	}

	var statsResp statsReportResult
	doJSON(http.MethodGet, "/stats?period=daily&date=2026-05-02", "", http.StatusOK, &statsResp)
	if len(statsResp.Users) != 2 || statsResp.Users[1].DaysReminded != 1 {
		t.Fatalf("unexpected statsResp: %+v", statsResp)
	}

	var postResp postStatsReportResult
	doJSON(http.MethodPost, "/stats/reports", `{"period":"daily","date":"2026-05-02"}`, http.StatusCreated, &postResp)
	if postResp.MessageID == "" {
		t.Fatalf("expected MessageID on posted stats report: %+v", postResp)
	}
	parentMsgs := mockSrv.Messages(integrationChannelID)
	if len(parentMsgs) != 1 || parentMsgs[0].ID != postResp.MessageID {
		t.Fatalf("expected stats report message in parent channel, got %+v", parentMsgs)
	}

	// Delete user.
	doJSON(http.MethodDelete, "/users/222222222222222222", "", http.StatusOK, nil)
}

func TestIntegrationPaginationMessagesAndArchivedThreads(t *testing.T) {
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	now := time.Date(2026, time.June, 20, 12, 0, 0, 0, loc)
	clock := func() time.Time { return now }

	mockSrv, mockTS := newIntegrationMock(t, clock)
	_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

	// Seed 125 archived threads with distinct archive timestamps so page 2 holds our target.
	// Target thread is the oldest (index 0, archived earliest -> appears on page 2).
	targetDate := time.Date(2026, time.January, 15, 10, 0, 0, 0, loc)
	targetThread, err := mockSrv.AddThread(mockdiscord.SeedThread{
		ParentID:         integrationChannelID,
		Name:             "Jan 15",
		CreatedAt:        targetDate,
		Archived:         true,
		ArchiveTimestamp: targetDate.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("seed target archived thread: %v", err)
	}
	for i := 1; i <= 124; i++ {
		d := targetDate.AddDate(0, 0, i)
		if _, err := mockSrv.AddThread(mockdiscord.SeedThread{
			ParentID:         integrationChannelID,
			Name:             fmt.Sprintf("Old %d", i),
			CreatedAt:        d,
			Archived:         true,
			ArchiveTimestamp: d.Add(24 * time.Hour),
		}); err != nil {
			t.Fatalf("seed archived thread %d: %v", i, err)
		}
	}

	// Seed 135 messages in targetThread:
	// - Oldest message (#0): bot reminder on Jan 15
	// - Second oldest (#1): Alice's Wordle submission AFTER reminder (so it sits on page 2!)
	// - Followed by 133 newer chatter messages (filling page 1 of 100 and part of page 2).
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: targetThread.ID,
		AuthorID:  integrationBotUserID,
		AuthorBot: true,
		Content:   "Reminder: <@111111111111111111> still needs to post today's Wordle or Scoredle.",
		Timestamp: time.Date(2026, time.January, 15, 15, 0, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed reminder: %v", err)
	}
	if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
		ChannelID: targetThread.ID,
		AuthorID:  "111111111111111111",
		Content:   "Wordle 1,306 4/6",
		Timestamp: time.Date(2026, time.January, 15, 16, 0, 0, 0, loc),
	}); err != nil {
		t.Fatalf("seed submission: %v", err)
	}
	for i := 0; i < 133; i++ {
		if _, err := mockSrv.AddMessage(mockdiscord.SeedMessage{
			ChannelID: targetThread.ID,
			AuthorID:  "999999999999999999",
			Content:   fmt.Sprintf("chatter #%d", i),
			Timestamp: time.Date(2026, time.January, 15, 16, 1, 0, 0, loc).Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("seed chatter %d: %v", i, err)
		}
	}

	// Call PUT /history/2026-01-15.
	req, _ := http.NewRequest(http.MethodPut, apiTS.URL+"/history/2026-01-15", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT /history/2026-01-15: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, string(body))
	}
	var scanResp scanHistoryResult
	if err := json.NewDecoder(resp.Body).Decode(&scanResp); err != nil {
		t.Fatalf("decode scanResp: %v", err)
	}
	if scanResp.ThreadSource != "archived" || scanResp.ThreadID != targetThread.ID {
		t.Fatalf("unexpected thread match: %+v", scanResp)
	}
	if len(scanResp.Complete) != 1 || scanResp.Complete[0] != "111111111111111111" || !scanResp.ReminderPresent {
		t.Fatalf("expected Alice complete + reminder present from page 2, got %+v", scanResp)
	}

	// Verify multi-page Discord API calls actually happened with before= cursors.
	archivedPages := 0
	archivedWithBefore := 0
	msgPages := 0
	msgWithBefore := 0
	for _, r := range mockSrv.Requests() {
		if strings.HasSuffix(r.Path, "/threads/archived/public") {
			archivedPages++
			if strings.Contains(r.Query, "before=") {
				archivedWithBefore++
			}
		}
		if strings.HasSuffix(r.Path, "/messages") {
			msgPages++
			if strings.Contains(r.Query, "before=") {
				msgWithBefore++
			}
		}
	}
	if archivedPages < 2 || archivedWithBefore < 1 {
		t.Fatalf("expected >=2 archived thread pages with before= cursor, got pages=%d withBefore=%d", archivedPages, archivedWithBefore)
	}
	if msgPages < 2 || msgWithBefore < 1 {
		t.Fatalf("expected >=2 message pages with before= cursor, got pages=%d withBefore=%d", msgPages, msgWithBefore)
	}
}

func TestIntegrationHTTPConcurrencySerialization(t *testing.T) {
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	now := time.Date(2026, time.July, 4, 12, 0, 0, 0, loc)
	clock := func() time.Time { return now }

	mockSrv, mockTS := newIntegrationMock(t, clock)
	_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

	// Add slight latency on thread creation so concurrent callers overlap.
	mockSrv.AddFault(mockdiscord.FaultRule{
		Method:     http.MethodPost,
		PathSuffix: "/threads",
		Delay:      40 * time.Millisecond,
	})

	const workers = 5
	statuses := make([]int, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
			if err != nil {
				t.Errorf("worker %d POST /threads: %v", idx, err)
				return
			}
			statuses[idx] = resp.StatusCode
			resp.Body.Close()
		}(i)
	}
	wg.Wait()

	createdCount, okCount := 0, 0
	for _, st := range statuses {
		switch st {
		case http.StatusCreated:
			createdCount++
		case http.StatusOK:
			okCount++
		}
	}
	if createdCount != 1 || okCount != workers-1 {
		t.Fatalf("concurrent POST /threads statuses = %v (want 1x201, %dx200)", statuses, workers-1)
	}
	if got := len(mockSrv.Threads(integrationChannelID)); got != 1 {
		t.Fatalf("threads created in mock Discord = %d, want 1", got)
	}

	// Same concurrency check for POST /reminders.
	mockSrv.ClearFaults()
	mockSrv.AddFault(mockdiscord.FaultRule{
		Method:     http.MethodPost,
		PathSuffix: "/messages",
		Delay:      40 * time.Millisecond,
	})
	remStatuses := make([]int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Post(apiTS.URL+"/reminders", "application/json", nil)
			if err != nil {
				t.Errorf("worker %d POST /reminders: %v", idx, err)
				return
			}
			remStatuses[idx] = resp.StatusCode
			resp.Body.Close()
		}(i)
	}
	wg.Wait()

	sentCount, skippedCount := 0, 0
	for _, st := range remStatuses {
		switch st {
		case http.StatusCreated:
			sentCount++
		case http.StatusOK:
			skippedCount++
		}
	}
	if sentCount != 1 || skippedCount != workers-1 {
		t.Fatalf("concurrent POST /reminders statuses = %v (want 1x201, %dx200)", remStatuses, workers-1)
	}
}

func TestIntegrationDiscordFaultsAndProtocolErrors(t *testing.T) {
	loc, err := time.LoadLocation(integrationTimezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	now := time.Date(2026, time.August, 10, 12, 0, 0, 0, loc)
	clock := func() time.Time { return now }

	t.Run("429 rate limit retries automatically via discordgo", func(t *testing.T) {
		mockSrv, mockTS := newIntegrationMock(t, clock)
		_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

		mockSrv.AddFault(mockdiscord.FaultRule{
			Method:     http.MethodPost,
			PathSuffix: "/threads",
			StatusCode: http.StatusTooManyRequests,
			RetryAfter: 0.02,
			Remaining:  1,
		})

		resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
		if err != nil {
			t.Fatalf("POST /threads: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, want 201 after 429 retry; body=%s", resp.StatusCode, string(body))
		}

		postThreads := 0
		for _, r := range mockSrv.Requests() {
			if r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/threads") {
				postThreads++
			}
		}
		if postThreads != 2 {
			t.Fatalf("expected 2 POST /threads attempts (initial 429 + retry), got %d", postThreads)
		}
	})

	t.Run("401 unauthorized maps to 502 Bad Gateway", func(t *testing.T) {
		_, mockTS := newIntegrationMock(t, clock)
		api, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)
		api.dg.Token = "Bot wrong-token"

		resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
		if err != nil {
			t.Fatalf("POST /threads: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
	})

	t.Run("404 unknown parent channel maps to 502 Bad Gateway", func(t *testing.T) {
		_, mockTS := newIntegrationMock(t, clock)
		api, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)
		api.cfg.ChannelID = "999999999999999999"

		resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
		if err != nil {
			t.Fatalf("POST /threads: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
	})

	t.Run("500 upstream error maps to 502 Bad Gateway", func(t *testing.T) {
		mockSrv, mockTS := newIntegrationMock(t, clock)
		_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

		mockSrv.AddFault(mockdiscord.FaultRule{
			Method:     http.MethodGet,
			PathSuffix: "/threads/active",
			StatusCode: http.StatusInternalServerError,
		})

		resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
		if err != nil {
			t.Fatalf("POST /threads: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
	})

	t.Run("partial failure when starter prompt fails after thread creation", func(t *testing.T) {
		mockSrv, mockTS := newIntegrationMock(t, clock)
		_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

		mockSrv.AddFault(mockdiscord.FaultRule{
			Method:     http.MethodPost,
			PathSuffix: "/messages",
			StatusCode: http.StatusInternalServerError,
			Remaining:  1,
		})

		resp, err := http.Post(apiTS.URL+"/threads", "application/json", nil)
		if err != nil {
			t.Fatalf("POST /threads: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body=%s", resp.StatusCode, string(body))
		}
		threads := mockSrv.Threads(integrationChannelID)
		if len(threads) != 1 {
			t.Fatalf("expected 1 created thread despite starter prompt failure, got %d", len(threads))
		}
		if !strings.Contains(string(body), threads[0].ID) || !strings.Contains(string(body), "starter prompt") {
			t.Fatalf("expected partial-failure message with thread ID %s, got: %s", threads[0].ID, string(body))
		}
	})

	t.Run("slow Discord response triggers 504 Gateway Timeout", func(t *testing.T) {
		mockSrv, mockTS := newIntegrationMock(t, clock)
		api, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)
		api.requestTimeout = 150 * time.Millisecond

		mockSrv.AddFault(mockdiscord.FaultRule{
			Method:     http.MethodGet,
			PathSuffix: "/threads/archived/public",
			Delay:      600 * time.Millisecond,
		})

		req, _ := http.NewRequest(http.MethodPut, apiTS.URL+"/history/2026-08-10", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT /history: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusGatewayTimeout {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, want 504; body=%s", resp.StatusCode, string(body))
		}
	})

	t.Run("ambiguous threads on same date return 409 Conflict", func(t *testing.T) {
		mockSrv, mockTS := newIntegrationMock(t, clock)
		_, apiTS, _ := newIntegrationAPIServer(t, mockTS.URL, clock)

		if _, err := mockSrv.AddThread(mockdiscord.SeedThread{
			ParentID:  integrationChannelID,
			Name:      "Aug 10",
			CreatedAt: time.Date(2026, time.August, 10, 8, 0, 0, 0, loc),
			Archived:  false,
		}); err != nil {
			t.Fatalf("seed active thread: %v", err)
		}
		if _, err := mockSrv.AddThread(mockdiscord.SeedThread{
			ParentID:         integrationChannelID,
			Name:             "Aug 10",
			CreatedAt:        time.Date(2026, time.August, 10, 9, 0, 0, 0, loc),
			Archived:         true,
			ArchiveTimestamp: time.Date(2026, time.August, 10, 10, 0, 0, 0, loc),
		}); err != nil {
			t.Fatalf("seed archived thread: %v", err)
		}

		req, _ := http.NewRequest(http.MethodPut, apiTS.URL+"/history/2026-08-10", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT /history: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status = %d, want 409; body=%s", resp.StatusCode, string(body))
		}
	})
}

func TestIntegrationCompiledBinarySmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping compiled binary smoke test in -short mode")
	}

	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "discord-wordle-bot")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	mockSrv, mockTS := newIntegrationMock(t, time.Now)
	cfgPath := writeIntegrationConfig(t, tmpDir, integrationBotToken, integrationChannelID, []string{"111111111111111111"})
	dbPath := filepath.Join(tmpDir, "wordle_history.db")
	env := append(os.Environ(), discordAPIBaseURLEnv+"="+mockTS.URL)

	// 1. Run compiled CLI `create-thread`.
	createCmd := exec.Command(binPath, "create-thread", "--config", cfgPath)
	createCmd.Env = env
	if out, err := createCmd.CombinedOutput(); err != nil {
		t.Fatalf("compiled create-thread failed: %v\n%s", err, string(out))
	}
	threads := mockSrv.Threads(integrationChannelID)
	if len(threads) != 1 {
		t.Fatalf("expected 1 thread created by binary, got %d", len(threads))
	}

	// 2. Pick a free local port and start compiled `serve`.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	serveAddr := ln.Addr().String()
	_ = ln.Close()

	serveCmd := exec.Command(binPath, "serve", "--config", cfgPath, "--db-path", dbPath, "--addr", serveAddr)
	serveCmd.Env = env
	var serveOut bytes.Buffer
	serveCmd.Stdout = &serveOut
	serveCmd.Stderr = &serveOut
	if err := serveCmd.Start(); err != nil {
		t.Fatalf("start serve binary: %v", err)
	}
	t.Cleanup(func() {
		if serveCmd.Process != nil {
			_ = serveCmd.Process.Kill()
		}
	})

	baseURL := "http://" + serveAddr
	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(baseURL + "/readyz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("compiled serve binary did not become ready:\n%s", serveOut.String())
	}

	// 3. Call POST /threads on running binary -> 200 OK (already created by CLI step).
	resp, err := http.Post(baseURL+"/threads", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /threads to binary: %v", err)
	}
	var threadResp createThreadResult
	if err := json.NewDecoder(resp.Body).Decode(&threadResp); err != nil {
		resp.Body.Close()
		t.Fatalf("decode threadResp: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || threadResp.Created || threadResp.ThreadID != threads[0].ID {
		t.Fatalf("unexpected POST /threads response: status=%d body=%+v", resp.StatusCode, threadResp)
	}

	// 4. Send SIGTERM and verify graceful exit 0.
	if err := serveCmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal SIGTERM: %v", err)
	}
	if err := serveCmd.Wait(); err != nil {
		t.Fatalf("serve binary exited with error after SIGTERM: %v\n%s", err, serveOut.String())
	}
	if !strings.Contains(serveOut.String(), "overriding Discord API base URL") {
		t.Fatalf("expected override warning in serve output:\n%s", serveOut.String())
	}
}
