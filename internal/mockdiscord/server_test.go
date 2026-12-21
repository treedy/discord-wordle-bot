package mockdiscord

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestSnowflakeForTimeRoundTrip(t *testing.T) {
	want := time.Date(2026, time.April, 18, 14, 30, 15, 123*int(time.Millisecond), time.UTC)
	id := SnowflakeForTime(want, 42)

	got, err := discordgo.SnowflakeTimestamp(id)
	if err != nil {
		t.Fatalf("SnowflakeTimestamp(%q) error = %v", id, err)
	}
	if !got.Equal(want) {
		t.Fatalf("SnowflakeTimestamp(%q) = %v, want %v", id, got.UTC(), want)
	}
}

func TestDiscordAuthAndEndpoints(t *testing.T) {
	now := time.Date(2026, time.April, 18, 13, 0, 0, 0, time.UTC)
	srv, ts := NewTestServer(t,
		WithBotToken("secret-token"),
		WithClock(func() time.Time { return now }),
	)
	srv.AddChannel("111", "wordle")

	// Unauthorized request returns 401.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v9/users/@me", nil)
	req.Header.Set("Authorization", "Bot wrong-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}

	// Authorized v9 and v10 both resolve /users/@me.
	for _, ver := range []string{"v9", "v10"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/"+ver+"/users/@me", nil)
		req.Header.Set("Authorization", "Bot secret-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", ver, err)
		}
		var u discordgo.User
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
			resp.Body.Close()
			t.Fatalf("%s decode user failed: %v", ver, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", ver, resp.StatusCode)
		}
		if u.ID != defaultBotUserID {
			t.Fatalf("%s user.ID = %q, want %q", ver, u.ID, defaultBotUserID)
		}
	}

	// Unknown channel returns 404.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/v9/channels/999/threads/active", nil)
	req.Header.Set("Authorization", "Bot secret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("404 request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown channel status = %d, want 404", resp.StatusCode)
	}
}

func TestControlEndpointsAndSeedReset(t *testing.T) {
	seedPath := filepath.Join(t.TempDir(), "seed.json")
	seedJSON := `{
		"bot_token": "dev-token",
		"bot_user": {"id": "777", "username": "dev-bot"},
		"channels": [{"id": "555", "name": "daily-wordle"}]
	}`
	if err := os.WriteFile(seedPath, []byte(seedJSON), 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	seed, err := LoadSeedFile(seedPath)
	if err != nil {
		t.Fatalf("LoadSeedFile: %v", err)
	}

	srv := New()
	if err := srv.SetInitialSeed(seed); err != nil {
		t.Fatalf("SetInitialSeed: %v", err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// Seed a thread via /_mock/threads.
	thBody := bytes.NewBufferString(`{"parent_id":"555","name":"Apr 18","created_at":"2026-04-18T12:00:00Z"}`)
	resp, err := http.Post(ts.URL+"/_mock/threads", "application/json", thBody)
	if err != nil {
		t.Fatalf("POST /_mock/threads: %v", err)
	}
	var createdThread discordgo.Channel
	if err := json.NewDecoder(resp.Body).Decode(&createdThread); err != nil {
		resp.Body.Close()
		t.Fatalf("decode thread: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}

	// Seed a user message via /_mock/messages.
	msgBody := bytes.NewBufferString(fmt.Sprintf(
		`{"channel_id":%q,"author_id":"101","content":"Wordle 1,000 3/6","timestamp":"2026-04-18T14:00:00Z"}`,
		createdThread.ID,
	))
	resp, err = http.Post(ts.URL+"/_mock/messages", "application/json", msgBody)
	if err != nil {
		t.Fatalf("POST /_mock/messages: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /_mock/messages status = %d, want 201", resp.StatusCode)
	}

	// Inspect /_mock/messages/{id}.
	resp, err = http.Get(ts.URL + "/_mock/messages/" + createdThread.ID)
	if err != nil {
		t.Fatalf("GET /_mock/messages: %v", err)
	}
	var msgs []*discordgo.Message
	if err := json.NewDecoder(resp.Body).Decode(&msgs); err != nil {
		resp.Body.Close()
		t.Fatalf("decode messages: %v", err)
	}
	resp.Body.Close()
	if len(msgs) != 1 || msgs[0].Author.ID != "101" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}

	// Reset clears seeded threads/messages while restoring initial seed channel.
	resp, err = http.Post(ts.URL+"/_mock/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /_mock/reset: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset status = %d, want 200", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/_mock/state")
	if err != nil {
		t.Fatalf("GET /_mock/state: %v", err)
	}
	var state controlStateResponse
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		resp.Body.Close()
		t.Fatalf("decode state: %v", err)
	}
	resp.Body.Close()
	if len(state.Channels) != 1 || state.Channels[0].ID != "555" {
		t.Fatalf("channels after reset = %+v, want channel 555", state.Channels)
	}
	if len(state.Threads) != 0 {
		t.Fatalf("threads after reset = %d, want 0", len(state.Threads))
	}
}
