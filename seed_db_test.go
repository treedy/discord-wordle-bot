package main

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func generateSeedSQLForTest(t *testing.T, timezone, today string) string {
	t.Helper()

	cmd := exec.Command("sh", filepath.Join("scripts", "seed-db.sh"),
		"--print-sql",
		"--timezone", timezone,
		"--today", today,
	)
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

			seedSQL := generateSeedSQLForTest(t, "America/New_York", dateStr)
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

	seedSQL := generateSeedSQLForTest(t, "America/New_York", "2026-12-26")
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
