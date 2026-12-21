package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	defaultDiscordHTTPTimeout = 30 * time.Second
	serverReadHeaderTimeout   = 5 * time.Second
	serverReadTimeout         = 15 * time.Second
	serverRequestTimeout      = 55 * time.Second
	serverWriteTimeout        = 60 * time.Second
	serverIdleTimeout         = 60 * time.Second
	serverShutdownTimeout     = 10 * time.Second
	maxJSONBodyBytes          = int64(1 << 20)
)

type apiServer struct {
	cfg             *Config
	store           *historyStore
	dg              *discordgo.Session
	now             func() time.Time
	infoLogger      *log.Logger
	errorLogger     *log.Logger
	requestTimeout  time.Duration
	discordWriteSem chan struct{}
}

type errorResponse struct {
	Error string `json:"error"`
}

type healthResponse struct {
	Status string `json:"status"`
}

type postStatsReportRequest struct {
	Period string `json:"period"`
	Date   string `json:"date"`
}

type putUserRequest struct {
	DisplayName string `json:"display_name"`
}

type userResponse struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
}

type listUsersResponse struct {
	Users           []userResponse `json:"users"`
	UsingFallback   bool           `json:"using_fallback"`
	FallbackUserIDs []string       `json:"fallback_user_ids"`
}

type deleteUserResponse struct {
	UserID   string   `json:"user_id"`
	Warnings []string `json:"warnings"`
}

func newAPIServer(cfg *Config, store *historyStore, dg *discordgo.Session, now func() time.Time, infoLogger, errorLogger *log.Logger) *apiServer {
	if now == nil {
		now = time.Now
	}
	if infoLogger == nil {
		infoLogger = log.New(io.Discard, "", 0)
	}
	if errorLogger == nil {
		errorLogger = log.New(io.Discard, "", 0)
	}
	return &apiServer{
		cfg:             cfg,
		store:           store,
		dg:              dg,
		now:             now,
		infoLogger:      infoLogger,
		errorLogger:     errorLogger,
		requestTimeout:  serverRequestTimeout,
		discordWriteSem: make(chan struct{}, 1),
	}
}

func (s *apiServer) withRequestTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.requestTimeout > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), s.requestTimeout)
			defer cancel()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *apiServer) acquireDiscordWrite(ctx context.Context) error {
	select {
	case s.discordWriteSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *apiServer) releaseDiscordWrite() {
	<-s.discordWriteSem
}

func (s *apiServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleAdminUI)
	mux.HandleFunc("POST /threads", s.handleCreateThread)
	mux.HandleFunc("POST /reminders", s.handleSendReminders)
	mux.HandleFunc("PUT /history/{date}", s.handleScanHistory)
	mux.HandleFunc("GET /stats", s.handleGetStats)
	mux.HandleFunc("POST /stats/reports", s.handlePostStatsReport)
	mux.HandleFunc("GET /users", s.handleListUsers)
	mux.HandleFunc("PUT /users/{id}", s.handlePutUser)
	mux.HandleFunc("DELETE /users/{id}", s.handleDeleteUser)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	return s.withRequestTimeout(withJSONMuxErrors(mux))
}

type muxFallbackWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *muxFallbackWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *muxFallbackWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *muxFallbackWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func withJSONMuxErrors(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}

		rec := &muxFallbackWriter{}
		mux.ServeHTTP(rec, r)

		switch rec.status {
		case http.StatusNotFound:
			writeError(w, http.StatusNotFound, "not found")
		case http.StatusMethodNotAllowed:
			if allow := rec.Header().Get("Allow"); allow != "" {
				w.Header().Set("Allow", allow)
			}
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		default:
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_, _ = w.Write(rec.body.Bytes())
		}
	})
}

func (s *apiServer) handleCreateThread(w http.ResponseWriter, r *http.Request) {
	if err := s.acquireDiscordWrite(r.Context()); err != nil {
		s.writeActionError(w, err)
		return
	}
	defer s.releaseDiscordWrite()

	result, err := ensureDailyThread(r.Context(), s.cfg, s.dg, s.now())
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, result)
}

func (s *apiServer) handleSendReminders(w http.ResponseWriter, r *http.Request) {
	if err := s.acquireDiscordWrite(r.Context()); err != nil {
		s.writeActionError(w, err)
		return
	}
	defer s.releaseDiscordWrite()

	result, err := sendTodayReminders(r.Context(), s.cfg, s.store, s.dg, s.now())
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	status := http.StatusOK
	if result.Action == reminderActionSent {
		status = http.StatusCreated
	}
	writeJSON(w, status, result)
}

func (s *apiServer) handleScanHistory(w http.ResponseWriter, r *http.Request) {
	targetDate, err := parseDateValue("date", r.PathValue("date"), s.cfg.Location)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	result, err := scanHistoryForDate(r.Context(), s.cfg, s.store, s.dg, targetDate)
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *apiServer) handleGetStats(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	period, err := parsePeriodValue("period", query.Get("period"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	targetDate, err := parseDateValue("date", query.Get("date"), s.cfg.Location)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	result, err := buildStatsReport(r.Context(), s.cfg, s.store, period, targetDate)
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *apiServer) handlePostStatsReport(w http.ResponseWriter, r *http.Request) {
	var req postStatsReportRequest
	if status, err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, status, err.Error())
		return
	}

	period, err := parsePeriodValue("period", req.Period)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	targetDate, err := parseDateValue("date", req.Date, s.cfg.Location)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	result, err := postStatsReport(r.Context(), s.cfg, s.store, s.dg, period, targetDate)
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, result)
}

func (s *apiServer) handleListUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.listUsers(r.Context())
	if err != nil {
		s.writeActionError(w, err)
		return
	}

	users := make([]userResponse, 0, len(rows))
	for _, row := range rows {
		users = append(users, userResponse{
			UserID:      row.UserID,
			DisplayName: row.DisplayName,
		})
	}

	fallbackIDs := make([]string, len(s.cfg.TrackedUserIDs))
	copy(fallbackIDs, s.cfg.TrackedUserIDs)

	writeJSON(w, http.StatusOK, listUsersResponse{
		Users:           users,
		UsingFallback:   len(users) == 0 && len(fallbackIDs) > 0,
		FallbackUserIDs: fallbackIDs,
	})
}

func (s *apiServer) handlePutUser(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.PathValue("id"))
	if userID == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if !discordIDPattern.MatchString(userID) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid id %q: must be a Discord snowflake", userID))
		return
	}

	var req putUserRequest
	if status, err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, status, err.Error())
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		writeError(w, http.StatusBadRequest, "display_name is required")
		return
	}

	if err := s.store.addUser(r.Context(), userID, displayName); err != nil {
		s.writeActionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, userResponse{
		UserID:      userID,
		DisplayName: displayName,
	})
}

func (s *apiServer) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.PathValue("id"))
	if userID == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if !discordIDPattern.MatchString(userID) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid id %q: must be a Discord snowflake", userID))
		return
	}

	if err := s.store.removeUser(r.Context(), userID); err != nil {
		s.writeActionError(w, err)
		return
	}

	warnings := make([]string, 0)
	if containsString(s.cfg.TrackedUserIDs, userID) {
		warnings = append(warnings, fmt.Sprintf("user id=%s is still listed in tracked_user_ids in config and is used as a fallback when no users are stored", userID))
	}

	writeJSON(w, http.StatusOK, deleteUserResponse{
		UserID:   userID,
		Warnings: warnings,
	})
}

func (s *apiServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

func (s *apiServer) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ping(r.Context()); err != nil {
		s.errorLogger.Printf("readiness check failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "database not ready")
		return
	}
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

func (s *apiServer) writeActionError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		msg := "request timed out"
		var threadErr *dailyThreadError
		if errors.As(err, &threadErr) && threadErr.op == "send starter prompt" && threadErr.threadID != "" {
			msg = fmt.Sprintf("created thread %s but request timed out sending starter prompt", threadErr.threadID)
		}
		s.errorLogger.Printf("request timeout: %v", err)
		writeError(w, http.StatusGatewayTimeout, msg)
		return
	}
	if errors.Is(err, context.Canceled) {
		writeError(w, http.StatusRequestTimeout, "request canceled")
		return
	}
	if errors.Is(err, errTodayThreadNotFound) || errors.Is(err, errHistoryThreadNotFound) || errors.Is(err, errUserNotFound) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if errors.Is(err, errAmbiguousHistoryThread) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}

	var threadErr *dailyThreadError
	if errors.As(err, &threadErr) {
		msg := threadErr.Error()
		if threadErr.op == "send starter prompt" && threadErr.threadID != "" {
			msg = fmt.Sprintf("created thread %s but failed to send starter prompt: %v", threadErr.threadID, threadErr.err)
		}
		s.errorLogger.Printf("discord API error: %s", msg)
		writeError(w, http.StatusBadGateway, msg)
		return
	}

	var apiErr *discordAPIError
	if errors.As(err, &apiErr) {
		s.errorLogger.Printf("discord API error: %v", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	s.errorLogger.Printf("internal server error: %v", err)
	writeError(w, http.StatusInternalServerError, err.Error())
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) (int, error) {
	if r.Body == nil {
		return http.StatusBadRequest, errors.New("request body is required")
	}

	limited := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return http.StatusRequestEntityTooLarge, errors.New("request body exceeds 1 MiB limit")
		}
		if errors.Is(err, io.EOF) {
			return http.StatusBadRequest, errors.New("request body is required")
		}
		return http.StatusBadRequest, fmt.Errorf("invalid JSON request body: %w", err)
	}

	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return http.StatusRequestEntityTooLarge, errors.New("request body exceeds 1 MiB limit")
		}
		if err == nil {
			return http.StatusBadRequest, errors.New("request body must contain exactly one JSON object")
		}
		return http.StatusBadRequest, fmt.Errorf("invalid trailing data in request body: %w", err)
	}

	return 0, nil
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("{\"error\":\"failed to encode JSON response\"}\n"))
		return
	}
	payload = append(payload, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

type contextRoundTripper struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t contextRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req.Clone(t.ctx))
}

func sessionForContext(ctx context.Context, dg *discordgo.Session) *discordgo.Session {
	if ctx == nil || ctx.Done() == nil || dg == nil || dg.Token == "" {
		return dg
	}
	if dg.Client != nil {
		if existing, ok := dg.Client.Transport.(contextRoundTripper); ok && existing.ctx == ctx {
			return dg
		}
	}
	reqSession, err := discordgo.New(dg.Token)
	if err != nil {
		return dg
	}
	if dg.Ratelimiter != nil {
		reqSession.Ratelimiter = dg.Ratelimiter
	}
	reqSession.ShouldRetryOnRateLimit = dg.ShouldRetryOnRateLimit
	reqSession.MaxRestRetries = dg.MaxRestRetries

	timeout := defaultDiscordHTTPTimeout
	var baseTransport http.RoundTripper
	if dg.Client != nil {
		if dg.Client.Timeout > 0 {
			timeout = dg.Client.Timeout
		}
		baseTransport = dg.Client.Transport
	}
	reqSession.Client = &http.Client{
		Timeout: timeout,
		Transport: contextRoundTripper{
			ctx:  ctx,
			base: baseTransport,
		},
	}
	return reqSession
}

func configureDiscordSessionTimeout(dg *discordgo.Session, timeout time.Duration) {
	if dg == nil {
		return
	}
	if dg.Client == nil {
		dg.Client = &http.Client{Timeout: timeout}
		return
	}
	clientCopy := *dg.Client
	clientCopy.Timeout = timeout
	dg.Client = &clientCopy
}

func runServe(cfgPath, dbPath, addr string, stdout, stderr io.Writer, now func() time.Time) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runServeWithContext(ctx, cfgPath, dbPath, addr, stdout, stderr, now)
}

func runServeWithContext(ctx context.Context, cfgPath, dbPath, addr string, stdout, stderr io.Writer, now func() time.Time) int {
	infoLogger := log.New(stdout, "", log.LstdFlags)
	errorLogger := log.New(stderr, "", log.LstdFlags)

	addr = strings.TrimSpace(addr)
	if addr == "" {
		errorLogger.Printf("configuration error: --addr is required")
		return exitConfigError
	}

	cfg, err := loadConfig(cfgPath)
	if err != nil {
		errorLogger.Printf("configuration error: %v", err)
		return exitConfigError
	}

	dg, err := newDiscordSession(cfg.BotToken)
	if err != nil {
		errorLogger.Printf("failed to create discord session: %v", err)
		return exitRuntimeError
	}
	if rawBaseURL := strings.TrimSpace(os.Getenv(discordAPIBaseURLEnv)); rawBaseURL != "" {
		infoLogger.Printf("WARNING: overriding Discord API base URL via %s=%s", discordAPIBaseURLEnv, rawBaseURL)
	}
	configureDiscordSessionTimeout(dg, defaultDiscordHTTPTimeout)

	resolvedDBPath := resolveDBPath(cfgPath, dbPath)
	store, err := openHistoryStore(resolvedDBPath)
	if err != nil {
		errorLogger.Printf("failed to open history store: %v", err)
		return exitRuntimeError
	}
	defer store.Close()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		errorLogger.Printf("failed to listen on %s: %v", addr, err)
		return exitRuntimeError
	}

	api := newAPIServer(cfg, store, dg, now, infoLogger, errorLogger)
	srv := &http.Server{
		Addr:              addr,
		Handler:           api.routes(),
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
	}

	infoLogger.Printf("HTTP server listening on %s timezone=%s db_path=%s", ln.Addr().String(), cfg.Timezone, resolvedDBPath)

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- srv.Serve(ln)
	}()

	select {
	case err := <-serveErrCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errorLogger.Printf("HTTP server error: %v", err)
			return exitRuntimeError
		}
		return exitSuccess
	case <-ctx.Done():
		infoLogger.Printf("shutting down HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		defer cancel()

		shutdownErr := srv.Shutdown(shutdownCtx)
		serveErr := <-serveErrCh

		if shutdownErr != nil {
			errorLogger.Printf("failed to gracefully shut down HTTP server: %v", shutdownErr)
			return exitRuntimeError
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errorLogger.Printf("HTTP server error during shutdown: %v", serveErr)
			return exitRuntimeError
		}
		infoLogger.Printf("HTTP server stopped")
		return exitSuccess
	}
}
