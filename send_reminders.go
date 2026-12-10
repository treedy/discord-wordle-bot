package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	reminderActionSent                   = "sent"
	reminderActionSkippedComplete        = "skipped_complete"
	reminderActionSkippedAlreadyReminded = "skipped_already_reminded"
)

var errTodayThreadNotFound = errors.New("no active thread for today")

type sendRemindersResult struct {
	Date        string   `json:"date"`
	Timezone    string   `json:"timezone"`
	ThreadID    string   `json:"thread_id"`
	ThreadName  string   `json:"thread_name"`
	Action      string   `json:"action"`
	Complete    []string `json:"complete"`
	Missing     []string `json:"missing"`
	MessageID   string   `json:"message_id,omitempty"`
	MessageText string   `json:"message,omitempty"`
}

func sendTodayReminders(ctx context.Context, cfg *Config, store *historyStore, dg *discordgo.Session, now time.Time) (*sendRemindersResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	reqDG := sessionForContext(ctx, dg)
	today := currentDay(now, cfg.Location)
	todayTitle := threadTitle(today)

	threads, err := listActiveThreadsFn(reqDG, cfg.ChannelID)
	if err != nil {
		return nil, &discordAPIError{op: "list active threads", err: err}
	}

	threadID, threadName := findTodayThread(threads, today)
	if threadID == "" {
		return nil, fmt.Errorf("%w (%s); create today's thread first", errTodayThreadNotFound, todayTitle)
	}

	return sendRemindersForThread(ctx, cfg, store, reqDG, threadID, threadName, today)
}

func sendRemindersForThread(ctx context.Context, cfg *Config, store *historyStore, dg *discordgo.Session, threadID, threadName string, today time.Time) (*sendRemindersResult, error) {
	reqDG := sessionForContext(ctx, dg)

	msgs, err := fetchMessagesInChannel(ctx, reqDG, threadID)
	if err != nil {
		return nil, &discordAPIError{op: "fetch messages in thread", err: err}
	}

	trackedIDs, _, _, err := store.resolveTrackedUsers(ctx, cfg.TrackedUserIDs)
	if err != nil {
		return nil, fmt.Errorf("load users from DB: %w", err)
	}

	complete, missing := completionStatus(trackedIDs, msgs)
	result := &sendRemindersResult{
		Date:       today.Format(scanDateLayout),
		Timezone:   cfg.Timezone,
		ThreadID:   threadID,
		ThreadName: threadName,
		Complete:   complete,
		Missing:    missing,
	}

	if len(missing) == 0 {
		result.Action = reminderActionSkippedComplete
		return result, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	currentUser, err := currentUserFn(reqDG)
	if err != nil {
		return nil, &discordAPIError{op: "resolve current bot user", err: err}
	}

	if hasSameDayReminder(msgs, currentUser.ID, today, cfg.Location) {
		result.Action = reminderActionSkippedAlreadyReminded
		return result, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reminder := formatReminderMessage(missing)
	sentMsg, err := sendChannelMessageFn(reqDG, threadID, reminder)
	if err != nil {
		return nil, &discordAPIError{op: "post reminder", err: err}
	}

	result.Action = reminderActionSent
	result.MessageText = reminder
	if sentMsg != nil {
		result.MessageID = sentMsg.ID
	}
	return result, nil
}

func runSendReminders(cfgPath, dbPath string, stdout, stderr io.Writer, now func() time.Time) int {
	infoLogger := log.New(stdout, "", log.LstdFlags)
	errorLogger := log.New(stderr, "", log.LstdFlags)

	setup, exitCode := setupTodayThread(cfgPath, infoLogger, errorLogger, now)
	if exitCode != exitSuccess {
		return exitCode
	}
	if setup.threadID == "" {
		errorLogger.Printf("no active thread for today (%s); run create-thread first", setup.todayTitle)
		return exitRuntimeError
	}

	return runSendRemindersForThread(setup.cfg, resolveDBPath(cfgPath, dbPath), setup.dg, setup.threadID, setup.today, infoLogger, errorLogger)
}

func runSendRemindersForThread(cfg *Config, dbPath string, dg *discordgo.Session, threadID string, today time.Time, infoLogger, errorLogger *log.Logger) int {
	store, err := openHistoryStore(dbPath)
	if err != nil {
		errorLogger.Printf("failed to open history store: %v", err)
		return exitRuntimeError
	}
	defer store.Close()

	result, err := sendRemindersForThread(context.Background(), cfg, store, dg, threadID, threadTitle(today), today)
	if err != nil {
		errorLogger.Printf("failed to %v", err)
		return exitRuntimeError
	}

	infoLogger.Printf("computed completion complete=%v missing=%v", result.Complete, result.Missing)

	switch result.Action {
	case reminderActionSkippedComplete:
		infoLogger.Printf("no tracked users missing; skipping reminder")
	case reminderActionSkippedAlreadyReminded:
		infoLogger.Printf("same-day reminder already exists in thread; skipping duplicate reminder")
	case reminderActionSent:
		infoLogger.Printf("posted reminder for missing=%v", result.Missing)
	}
	return exitSuccess
}
