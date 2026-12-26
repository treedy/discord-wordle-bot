package main

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func generateSeedSQLForTest(t *testing.T, timezone, today string, reset bool) string {
	t.Helper()

	args := []string{
		filepath.Join("scripts", "seed-db.sh"),
		"--print-sql",
		"--timezone", timezone,
		"--today", today,
	}
	if reset {
		args = append(args, "--reset")
	}

	cmd := exec.Command("sh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("scripts/seed-db.sh --print-sql failed: %v (stderr=%q)", err, stderr.String())
	}

	var filtered []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ".") {
			continue
		}
		filtered = append(filtered, line)
	}
	return strings.Join(filtered, "\n")
}

func TestSeedDBSQLIsCompatibleWithHistoryStoreAndStatsReports(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}

	// Verify both a regular date and Sunday / Jan 1 boundaries so daily/weekly/monthly/yearly
	// reports are guaranteed to have realistic stats on any calendar day.
	dates := []string{"2026-12-26", "2026-12-27", "2026-01-01"}
	for _, dateStr := range dates {
		t.Run(dateStr, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "wordle_history.db")
			store, err := openHistoryStore(dbPath)
			if err != nil {
				t.Fatalf("openHistoryStore() error = %v", err)
			}
			defer store.Close()

			seedSQL := generateSeedSQLForTest(t, "America/New_York", dateStr, false)
			if _, err := store.db.ExecContext(ctx, seedSQL); err != nil {
				t.Fatalf("execute seed SQL error = %v", err)
			}

			trackedIDs, displayNames, usingFallback, err := store.resolveTrackedUsers(ctx, []string{"999999999999999999"})
			if err != nil {
				t.Fatalf("resolveTrackedUsers() error = %v", err)
			}
			if usingFallback {
				t.Fatal("resolveTrackedUsers() usingFallback = true, want false after seeding")
			}
			if len(trackedIDs) != 5 {
				t.Fatalf("len(trackedIDs) = %d, want 5", len(trackedIDs))
			}

			cfg := &Config{
				Timezone: "America/New_York",
				Location: loc,
			}
			targetDate, err := parseScanDate(dateStr, loc)
			if err != nil {
				t.Fatalf("parseScanDate() error = %v", err)
			}

			for _, period := range supportedReportPeriods {
				report, err := buildStatsReport(ctx, cfg, store, period, targetDate)
				if err != nil {
					t.Fatalf("buildStatsReport(%s) error = %v", period, err)
				}
				if len(report.Users) != 5 {
					t.Fatalf("%s report users = %d, want 5", period, len(report.Users))
				}

				hasSolved := false
				hasMisses := false
				hasReminded := false
				hasMissingImpact := false
				for _, u := range report.Users {
					if u.DisplayName == "" || displayNames[u.UserID] != u.DisplayName {
						t.Fatalf("%s user %q missing display name: %+v", period, u.UserID, u)
					}
					if !strings.Contains(report.Table, u.DisplayName) {
						t.Fatalf("%s report table missing display name %q:\n%s", period, u.DisplayName, report.Table)
					}
					if u.Best != nil && u.Worst != nil && u.Avg != nil {
						hasSolved = true
					}
					if u.Misses > 0 {
						hasMisses = true
					}
					if u.DaysReminded > 0 {
						hasReminded = true
					}
					if (u.Avg == nil && u.AdjustedAvg != nil) || (u.Avg != nil && u.AdjustedAvg != nil && *u.AdjustedAvg > *u.Avg) {
						hasMissingImpact = true
					}
				}
				if !hasSolved || !hasMisses || !hasReminded || !hasMissingImpact {
					t.Fatalf("%s report missing expected realistic metrics (solved=%v misses=%v reminded=%v missingImpact=%v): %+v",
						period, hasSolved, hasMisses, hasReminded, hasMissingImpact, report.Users)
				}

				startDate, endDate, err := reportPeriodBounds(period, targetDate)
				if err != nil {
					t.Fatalf("reportPeriodBounds(%s) error = %v", period, err)
				}
				subs, _, err := store.queryPeriodStats(ctx, startDate, endDate)
				if err != nil {
					t.Fatalf("queryPeriodStats(%s) error = %v", period, err)
				}
				hasMissingRow := false
				for _, s := range subs {
					if s.Guesses == -1 {
						hasMissingRow = true
						break
					}
				}
				if !hasMissingRow {
					t.Fatalf("%s period [%s, %s) has no missing (-1) submission rows", period, startDate.Format(scanDateLayout), endDate.Format(scanDateLayout))
				}
			}
		})
	}
}

func TestSeedDBPreservesExistingHistoryStoreRows(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "wordle_history.db")
	store, err := openHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("openHistoryStore() error = %v", err)
	}
	defer store.Close()

	if err := store.addUser(ctx, "123456789012345678", "Existing Alice"); err != nil {
		t.Fatalf("addUser() error = %v", err)
	}
	targetDate, err := parseScanDate("2026-12-26", loc)
	if err != nil {
		t.Fatalf("parseScanDate() error = %v", err)
	}
	existingSubAt := time.Date(2026, time.December, 26, 11, 0, 0, 0, time.UTC)
	existingRemAt := time.Date(2026, time.December, 26, 17, 0, 0, 0, time.UTC)
	if err := store.writeScanHistory(ctx, []historySubmissionRecord{{
		ThreadDate:  targetDate,
		UserID:      "123456789012345678",
		Guesses:     1,
		SubmittedAt: &existingSubAt,
		Source:      "tracked-submission",
	}}, historyReminderRecord{
		ThreadDate: targetDate,
		RemindedAt: &existingRemAt,
	}); err != nil {
		t.Fatalf("writeScanHistory() error = %v", err)
	}

	seedSQL := generateSeedSQLForTest(t, "America/New_York", "2026-12-26", false)
	if _, err := store.db.ExecContext(ctx, seedSQL); err != nil {
		t.Fatalf("execute seed SQL error = %v", err)
	}

	var displayName string
	if err := store.db.QueryRowContext(ctx, `SELECT display_name FROM users WHERE user_id = '123456789012345678'`).Scan(&displayName); err != nil {
		t.Fatalf("query user error = %v", err)
	}
	if displayName != "Existing Alice" {
		t.Fatalf("display_name = %q, want %q", displayName, "Existing Alice")
	}

	var guesses int
	var submittedAt, source string
	if err := store.db.QueryRowContext(ctx, `SELECT guesses, submitted_at, source FROM submissions WHERE thread_date = '2026-12-26' AND user_id = '123456789012345678'`).Scan(&guesses, &submittedAt, &source); err != nil {
		t.Fatalf("query submission error = %v", err)
	}
	if guesses != 1 || submittedAt != "2026-12-26T11:00:00Z" || source != "tracked-submission" {
		t.Fatalf("preserved submission = (%d, %q, %q), want (1, 2026-12-26T11:00:00Z, tracked-submission)", guesses, submittedAt, source)
	}

	var remindedAt string
	if err := store.db.QueryRowContext(ctx, `SELECT reminded_at FROM reminders WHERE thread_date = '2026-12-26'`).Scan(&remindedAt); err != nil {
		t.Fatalf("query reminder error = %v", err)
	}
	if remindedAt != "2026-12-26T17:00:00Z" {
		t.Fatalf("preserved reminded_at = %q, want %q", remindedAt, "2026-12-26T17:00:00Z")
	}
}

func TestSeedDBResetWipesAndReseedsOpenWALStoreAndAPI(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "wordle_history.db")
	store, err := openHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("openHistoryStore() error = %v", err)
	}
	defer store.Close()

	cfg := &Config{
		BotToken:       "secret-token",
		ChannelID:      "123456789012345678",
		TrackedUserIDs: []string{"999999999999999999"},
		StarterPrompt:  defaultStarterPrompt,
		Timezone:       "America/New_York",
		Location:       loc,
	}
	fixedNow := time.Date(2026, time.December, 26, 19, 30, 0, 0, time.UTC)
	api := newAPIServer(cfg, store, nil, func() time.Time { return fixedNow }, nil, nil)

	// Populate existing users, in-window scanned history, and out-of-window rows.
	if err := store.addUser(ctx, "123456789012345678", "Existing Alice"); err != nil {
		t.Fatalf("addUser(Existing Alice) error = %v", err)
	}
	if err := store.addUser(ctx, "999999999999999999", "Zoe"); err != nil {
		t.Fatalf("addUser(Zoe) error = %v", err)
	}
	inWindowDate, err := parseScanDate("2026-12-26", loc)
	if err != nil {
		t.Fatalf("parseScanDate(inWindow) error = %v", err)
	}
	outWindowDate, err := parseScanDate("2026-01-01", loc)
	if err != nil {
		t.Fatalf("parseScanDate(outWindow) error = %v", err)
	}
	existingSubAt := time.Date(2026, time.December, 26, 11, 0, 0, 0, time.UTC)
	existingRemAt := time.Date(2026, time.December, 26, 17, 0, 0, 0, time.UTC)
	if err := store.writeScanHistory(ctx, []historySubmissionRecord{{
		ThreadDate:  inWindowDate,
		UserID:      "123456789012345678",
		Guesses:     1,
		SubmittedAt: &existingSubAt,
		Source:      "tracked-submission",
	}}, historyReminderRecord{
		ThreadDate: inWindowDate,
		RemindedAt: &existingRemAt,
	}); err != nil {
		t.Fatalf("writeScanHistory(inWindow) error = %v", err)
	}
	outSubAt := time.Date(2026, time.January, 1, 14, 0, 0, 0, time.UTC)
	if err := store.writeScanHistory(ctx, []historySubmissionRecord{{
		ThreadDate:  outWindowDate,
		UserID:      "999999999999999999",
		Guesses:     2,
		SubmittedAt: &outSubAt,
		Source:      "tracked-submission",
	}}, historyReminderRecord{
		ThreadDate: outWindowDate,
	}); err != nil {
		t.Fatalf("writeScanHistory(outWindow) error = %v", err)
	}

	// Execute reset SQL from a separate SQLite connection while the server store stays open (WAL mode).
	resetSQL := generateSeedSQLForTest(t, "America/New_York", "2026-12-26", true)
	externalDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open(external) error = %v", err)
	}
	defer externalDB.Close()
	if _, err := externalDB.ExecContext(ctx, resetSQL); err != nil {
		t.Fatalf("execute reset seed SQL over WAL error = %v", err)
	}

	// Verify /users reflects only the 5 seeded users with fresh display names.
	usersReq := httptest.NewRequest(http.MethodGet, "/users", nil)
	usersRec := httptest.NewRecorder()
	api.routes().ServeHTTP(usersRec, usersReq)
	if usersRec.Code != http.StatusOK {
		t.Fatalf("GET /users status = %d, want 200 (body=%q)", usersRec.Code, usersRec.Body.String())
	}
	var gotUsers listUsersResponse
	decodeJSONResponse(t, usersRec, &gotUsers)
	if gotUsers.UsingFallback {
		t.Fatal("GET /users using_fallback = true, want false after reset")
	}
	wantUsers := []userResponse{
		{UserID: "123456789012345678", DisplayName: "Alice"},
		{UserID: "234567890123456789", DisplayName: "Bob"},
		{UserID: "345678901234567890", DisplayName: "Carol"},
		{UserID: "456789012345678901", DisplayName: "Dave"},
		{UserID: "567890123456789012", DisplayName: "Eve"},
	}
	if len(gotUsers.Users) != len(wantUsers) {
		t.Fatalf("GET /users count = %d, want %d (%+v)", len(gotUsers.Users), len(wantUsers), gotUsers.Users)
	}
	for i, want := range wantUsers {
		if gotUsers.Users[i] != want {
			t.Fatalf("GET /users[%d] = %+v, want %+v", i, gotUsers.Users[i], want)
		}
	}

	// Verify out-of-window date 2026-01-01 was wiped (no solved submissions remain).
	oldStatsReq := httptest.NewRequest(http.MethodGet, "/stats?period=daily&date=2026-01-01", nil)
	oldStatsRec := httptest.NewRecorder()
	api.routes().ServeHTTP(oldStatsRec, oldStatsReq)
	if oldStatsRec.Code != http.StatusOK {
		t.Fatalf("GET /stats(2026-01-01) status = %d, want 200", oldStatsRec.Code)
	}
	var oldReport statsReportResult
	decodeJSONResponse(t, oldStatsRec, &oldReport)
	for _, u := range oldReport.Users {
		if u.Best != nil || u.Worst != nil || u.Avg != nil || u.Misses != 0 || u.DaysReminded != 0 {
			t.Fatalf("expected wiped stats for 2026-01-01, got %+v", u)
		}
	}

	// Verify daily/weekly/monthly/yearly /stats reflect only the freshly seeded dataset.
	for _, period := range supportedReportPeriods {
		req := httptest.NewRequest(http.MethodGet, "/stats?period="+string(period)+"&date=2026-12-26", nil)
		rec := httptest.NewRecorder()
		api.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /stats(%s) status = %d, want 200 (body=%q)", period, rec.Code, rec.Body.String())
		}
		var report statsReportResult
		decodeJSONResponse(t, rec, &report)
		if len(report.Users) != 5 {
			t.Fatalf("GET /stats(%s) users = %d, want 5", period, len(report.Users))
		}
		if strings.Contains(report.Table, "Zoe") || strings.Contains(report.Table, "Existing Alice") {
			t.Fatalf("GET /stats(%s) table still contains pre-reset user:\n%s", period, report.Table)
		}
		// Alice's pre-reset daily score was 1; freshly seeded 2026-12-26 score is 3.
		if period == reportPeriodDaily {
			for _, u := range report.Users {
				if u.UserID == "123456789012345678" {
					if u.Best == nil || *u.Best != 3 || u.DaysReminded != 1 {
						t.Fatalf("daily Alice after reset = %+v, want Best=3 DaysReminded=1", u)
					}
				}
			}
		}
	}
}
