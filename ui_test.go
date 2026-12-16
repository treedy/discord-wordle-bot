package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPAdminUI(t *testing.T) {
	// 2026-04-19T02:30:00Z is 2026-04-18 22:30 in America/New_York.
	fixedNow := time.Date(2026, time.April, 19, 2, 30, 0, 0, time.UTC)
	api, _ := newTestAPIServer(t, []string{"234567890123456789"}, fixedNow)
	handler := api.routes()

	t.Run("GET / renders self-contained HTML with bot timezone and clock metadata", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want %q", ct, "text/html; charset=utf-8")
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want %q", cc, "no-store")
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want %q", nosniff, "nosniff")
		}

		body := rec.Body.String()
		for _, want := range []string{
			`data-timezone="America/New_York"`,
			`data-today="2026-04-18"`,
			`data-today-title="Apr 18"`,
			fmt.Sprintf(`data-server-now-ms="%d"`, fixedNow.UnixMilli()),
			`value="2026-04-18"`,
			`<style>`,
			`prefers-color-scheme: dark`,
			`<script>`,
			`function resolveApiPath(`,
			`function getBotToday(`,
			`function handleImportFallbackUsers(`,
			`Disable config.json fallback?`,
			`apiRequest("healthz")`,
			`apiRequest("readyz")`,
			`apiRequest("threads"`,
			`apiRequest("reminders"`,
			`apiRequest("stats/reports"`,
			`apiRequest("users")`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("HTML body missing %q", want)
			}
		}

		for _, forbidden := range []string{
			api.cfg.BotToken,
			`href="ui/`,
			`src="ui/`,
			`apiRequest("/`,
			`ZgotmplZ`,
		} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("HTML body must not contain %q", forbidden)
			}
		}
	})

	t.Run("HEAD / returns 200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want %q", ct, "text/html; charset=utf-8")
		}
	})

	t.Run("POST / returns JSON 405 with Allow header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
			t.Fatalf("Allow = %q, want GET", allow)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if got.Error != "method not allowed" {
			t.Fatalf("error = %q, want %q", got.Error, "method not allowed")
		}
	})

	t.Run("unknown /ui path returns JSON 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/app.css", nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
		var got errorResponse
		decodeJSONResponse(t, rec, &got)
		if got.Error != "not found" {
			t.Fatalf("error = %q, want %q", got.Error, "not found")
		}
	})
}
