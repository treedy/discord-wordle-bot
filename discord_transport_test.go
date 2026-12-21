package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestParseDiscordAPIBaseURL(t *testing.T) {
	valid := []string{
		"",
		"   ",
		"http://127.0.0.1:8081",
		"https://mock-discord.local:8443/prefix",
	}
	for _, raw := range valid {
		if _, err := parseDiscordAPIBaseURL(raw); err != nil {
			t.Errorf("parseDiscordAPIBaseURL(%q) unexpected error: %v", raw, err)
		}
	}

	invalid := []string{
		"ftp://127.0.0.1:8081",
		"127.0.0.1:8081",
		"http:///no-host",
		"http://127.0.0.1:8081?foo=bar",
		"http://127.0.0.1:8081#frag",
	}
	for _, raw := range invalid {
		if _, err := parseDiscordAPIBaseURL(raw); err == nil {
			t.Errorf("parseDiscordAPIBaseURL(%q) expected error, got nil", raw)
		}
	}
}

func TestDiscordBaseURLRoundTripperRewritesOnlyDiscordHost(t *testing.T) {
	baseURL, err := parseDiscordAPIBaseURL("http://127.0.0.1:9999/mock")
	if err != nil {
		t.Fatalf("parseDiscordAPIBaseURL: %v", err)
	}

	var captured *http.Request
	rt := discordBaseURLRoundTripper{
		baseURL: baseURL,
		base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			captured = r
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
			}, nil
		}),
	}

	req, _ := http.NewRequest(http.MethodGet, "https://discord.com/api/v9/channels/123/messages?limit=100", nil)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip discord request: %v", err)
	}
	if got, want := captured.URL.String(), "http://127.0.0.1:9999/mock/api/v9/channels/123/messages?limit=100"; got != want {
		t.Fatalf("rewritten URL = %q, want %q", got, want)
	}
	if captured.Host != "127.0.0.1:9999" {
		t.Fatalf("rewritten Host = %q, want 127.0.0.1:9999", captured.Host)
	}

	otherReq, _ := http.NewRequest(http.MethodGet, "https://example.com/status", nil)
	if _, err := rt.RoundTrip(otherReq); err != nil {
		t.Fatalf("RoundTrip non-discord request: %v", err)
	}
	if got, want := captured.URL.String(), "https://example.com/status"; got != want {
		t.Fatalf("non-discord URL was mutated: got %q, want %q", got, want)
	}
}

func TestDefaultNewDiscordSessionRejectsInvalidBaseURLAndPreservesTransportInSessionForContext(t *testing.T) {
	t.Setenv(discordAPIBaseURLEnv, "not-a-url")
	if _, err := defaultNewDiscordSession("token"); err == nil {
		t.Fatal("expected error for invalid DISCORD_API_BASE_URL")
	}

	t.Setenv(discordAPIBaseURLEnv, "http://127.0.0.1:8081")
	dg, err := defaultNewDiscordSession("token")
	if err != nil {
		t.Fatalf("defaultNewDiscordSession: %v", err)
	}
	if _, ok := dg.Client.Transport.(discordBaseURLRoundTripper); !ok {
		t.Fatalf("dg.Client.Transport = %T, want discordBaseURLRoundTripper", dg.Client.Transport)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reqDG := sessionForContext(ctx, dg)
	crt, ok := reqDG.Client.Transport.(contextRoundTripper)
	if !ok {
		t.Fatalf("reqDG.Client.Transport = %T, want contextRoundTripper", reqDG.Client.Transport)
	}
	if _, ok := crt.base.(discordBaseURLRoundTripper); !ok {
		t.Fatalf("contextRoundTripper.base = %T, want discordBaseURLRoundTripper", crt.base)
	}
}
