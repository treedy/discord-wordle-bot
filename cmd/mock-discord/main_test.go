package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMockDiscordCLIRunAndShutdown(t *testing.T) {
	seedPath := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(seedPath, []byte(`{"channels":[{"id":"12345","name":"wordle"}]}`), 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--addr", "127.0.0.1:0", "--seed", seedPath}, &stdout, &stderr)
	}()

	// Wait until server logs its bound address.
	deadline := time.Now().Add(3 * time.Second)
	var addr string
	for time.Now().Before(deadline) {
		out := stdout.String()
		if idx := strings.Index(out, "listening on "); idx != -1 {
			line := out[idx+len("listening on "):]
			if nl := strings.IndexByte(line, '\n'); nl != -1 {
				addr = strings.TrimSpace(line[:nl])
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if addr == "" {
		cancel()
		t.Fatalf("server did not start; stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	resp, err := http.Get("http://" + addr + "/_mock/state")
	if err != nil {
		cancel()
		t.Fatalf("GET /_mock/state: %v", err)
	}
	var state struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		resp.Body.Close()
		cancel()
		t.Fatalf("decode state: %v", err)
	}
	resp.Body.Close()
	if len(state.Channels) != 1 || state.Channels[0].ID != "12345" {
		cancel()
		t.Fatalf("unexpected channels: %+v", state.Channels)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mock-discord shutdown")
	}
}
