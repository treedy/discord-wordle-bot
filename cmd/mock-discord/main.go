package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/treedy/discord-wordle-bot/internal/mockdiscord"
)

const (
	defaultAddr        = ":8081"
	defaultChannelName = "wordle"
	shutdownTimeout    = 5 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func withRequestLogging(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path != "/healthz" {
			logger.Printf("%s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Microsecond))
		}
	})
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	infoLogger := log.New(stdout, "mock-discord ", log.LstdFlags)
	errorLogger := log.New(stderr, "mock-discord ", log.LstdFlags)

	fs := flag.NewFlagSet("mock-discord", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", envOrDefault("MOCK_DISCORD_ADDR", defaultAddr), "HTTP listen address")
	botToken := fs.String("bot-token", envOrDefault("MOCK_DISCORD_BOT_TOKEN", ""), "Expected bot token (empty disables token check)")
	channelID := fs.String("channel-id", envOrDefault("MOCK_DISCORD_CHANNEL_ID", ""), "Optional parent channel ID to pre-seed")
	channelName := fs.String("channel-name", envOrDefault("MOCK_DISCORD_CHANNEL_NAME", defaultChannelName), "Name for pre-seeded parent channel")
	seedFile := fs.String("seed", envOrDefault("MOCK_DISCORD_SEED_FILE", ""), "Optional path to JSON seed file")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	var opts []mockdiscord.Option
	if tok := strings.TrimSpace(*botToken); tok != "" {
		opts = append(opts, mockdiscord.WithBotToken(tok))
	}
	mockSrv := mockdiscord.New(opts...)

	if path := strings.TrimSpace(*seedFile); path != "" {
		seed, err := mockdiscord.LoadSeedFile(path)
		if err != nil {
			errorLogger.Printf("failed to load seed file %q: %v", path, err)
			return 2
		}
		if err := mockSrv.SetInitialSeed(seed); err != nil {
			errorLogger.Printf("failed to apply seed file %q: %v", path, err)
			return 2
		}
		infoLogger.Printf("loaded seed file %s", path)
	}

	if chID := strings.TrimSpace(*channelID); chID != "" {
		mockSrv.AddChannel(chID, strings.TrimSpace(*channelName))
		infoLogger.Printf("seeded parent channel id=%s name=%q", chID, strings.TrimSpace(*channelName))
	}

	ln, err := net.Listen("tcp", strings.TrimSpace(*addr))
	if err != nil {
		errorLogger.Printf("failed to listen on %s: %v", *addr, err)
		return 1
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           withRequestLogging(infoLogger, mockSrv),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	infoLogger.Printf("listening on %s", ln.Addr().String())

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errorLogger.Printf("server error: %v", err)
			return 1
		}
		return 0
	case <-ctx.Done():
		infoLogger.Printf("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			errorLogger.Printf("shutdown error: %v", err)
			return 1
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			errorLogger.Printf("server error during shutdown: %v", err)
			return 1
		}
		return 0
	}
}
