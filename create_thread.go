package main

import (
	"context"
	"errors"
	"io"
	"log"
	"time"

	"github.com/bwmarrin/discordgo"
)

type dailyThreadError struct {
	op       string
	threadID string
	err      error
}

func (e *dailyThreadError) Error() string {
	return e.op + ": " + e.err.Error()
}

func (e *dailyThreadError) Unwrap() error {
	return e.err
}

type createThreadResult struct {
	Date       string `json:"date"`
	Timezone   string `json:"timezone"`
	ThreadID   string `json:"thread_id"`
	ThreadName string `json:"thread_name"`
	Created    bool   `json:"created"`
}

func createDailyThread(s *discordgo.Session, channelID, threadName, starterPrompt string) (*discordgo.Channel, error) {
	threadChannel, err := createThreadFn(s, channelID, threadName)
	if err != nil {
		return nil, &dailyThreadError{op: "create thread", err: err}
	}

	if _, err := sendChannelMessageFn(s, threadChannel.ID, starterPrompt); err != nil {
		return nil, &dailyThreadError{op: "send starter prompt", threadID: threadChannel.ID, err: err}
	}

	return threadChannel, nil
}

func ensureDailyThread(ctx context.Context, cfg *Config, dg *discordgo.Session, now time.Time) (*createThreadResult, error) {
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
	if threadID != "" {
		return &createThreadResult{
			Date:       today.Format(scanDateLayout),
			Timezone:   cfg.Timezone,
			ThreadID:   threadID,
			ThreadName: threadName,
			Created:    false,
		}, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	threadChannel, err := createDailyThread(reqDG, cfg.ChannelID, todayTitle, cfg.StarterPrompt)
	if err != nil {
		return nil, err
	}
	name := threadChannel.Name
	if name == "" {
		name = todayTitle
	}

	return &createThreadResult{
		Date:       today.Format(scanDateLayout),
		Timezone:   cfg.Timezone,
		ThreadID:   threadChannel.ID,
		ThreadName: name,
		Created:    true,
	}, nil
}

func runCreateThread(cfgPath, dbPath string, stdout, stderr io.Writer, now func() time.Time) int {
	// dbPath is reserved for parity with other run* helpers and future use.
	_ = dbPath

	infoLogger := log.New(stdout, "", log.LstdFlags)
	errorLogger := log.New(stderr, "", log.LstdFlags)

	setup, exitCode := setupTodayThread(cfgPath, infoLogger, errorLogger, now)
	if exitCode != exitSuccess {
		return exitCode
	}
	if setup.threadID != "" {
		return exitSuccess
	}

	if _, err := createDailyThread(setup.dg, setup.cfg.ChannelID, setup.todayTitle, setup.cfg.StarterPrompt); err != nil {
		var threadErr *dailyThreadError
		if errors.As(err, &threadErr) && threadErr.op == "send starter prompt" {
			errorLogger.Printf("failed to send thread starter message: %v", threadErr.err)
			return exitRuntimeError
		}
		errorLogger.Printf("failed to create daily thread: %v", err)
		return exitRuntimeError
	}

	infoLogger.Printf("created daily thread name=%q; exiting without reminder", setup.todayTitle)
	return exitSuccess
}
