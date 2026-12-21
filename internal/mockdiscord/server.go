package mockdiscord

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	// discordEpochMS is the Discord snowflake epoch (2015-01-01T00:00:00.000Z).
	discordEpochMS    = int64(1420070400000)
	defaultBotUserID  = "900000000000000001"
	defaultBotName    = "wordle-bot"
	defaultGuildID    = "100000000000000001"
	defaultPageLimit  = 50
	maxPageLimit      = 100
	maxControlBodyLen = int64(1 << 20)
)

// SnowflakeForTime encodes t into a Discord snowflake ID with the given
// 12-bit sequence increment (0..4095).
func SnowflakeForTime(t time.Time, seq int64) string {
	ms := t.UTC().UnixMilli() - discordEpochMS
	if ms < 0 {
		ms = 0
	}
	id := (ms << 22) | (seq & 0xfff)
	return strconv.FormatInt(id, 10)
}

// RecordedRequest captures a single Discord REST API request handled by Server.
type RecordedRequest struct {
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Query  string    `json:"query,omitempty"`
	Time   time.Time `json:"time"`
}

// FaultRule injects a synthetic HTTP response or delay for matching Discord REST
// requests. A rule matches when Method is empty or equals r.Method, and PathPrefix
// / PathSuffix (if non-empty) match r.URL.Path.
type FaultRule struct {
	Method     string        `json:"method,omitempty"`
	PathPrefix string        `json:"path_prefix,omitempty"`
	PathSuffix string        `json:"path_suffix,omitempty"`
	StatusCode int           `json:"status_code,omitempty"`
	RetryAfter float64       `json:"retry_after,omitempty"`
	Delay      time.Duration `json:"delay,omitempty"`
	Body       string        `json:"body,omitempty"`
	// Remaining limits how many matching requests trigger this fault.
	// 0 means unlimited; >0 decrements on each match until exhausted.
	Remaining int `json:"remaining,omitempty"`

	unlimited bool
}

// Option configures a mock Discord Server.
type Option func(*Server)

// WithBotToken sets the expected Bot token (with or without a "Bot " prefix).
func WithBotToken(token string) Option {
	return func(s *Server) {
		s.botToken = normalizeToken(token)
	}
}

// WithBotUser configures the user returned by GET /api/v{9,10}/users/@me and
// used as Author for bot-posted messages.
func WithBotUser(u *discordgo.User) Option {
	return func(s *Server) {
		if u == nil {
			return
		}
		copyUser := *u
		s.botUser = &copyUser
	}
}

// WithClock overrides the clock used for generated snowflakes and message timestamps.
func WithClock(now func() time.Time) Option {
	return func(s *Server) {
		if now != nil {
			s.now = now
		}
	}
}

// Server is an in-memory HTTP mock implementing the Discord REST endpoints used
// by discord-wordle-bot plus /_mock/* control endpoints for local dev and testing.
type Server struct {
	mu          sync.Mutex
	botToken    string
	botUser     *discordgo.User
	now         func() time.Time
	seq         int64
	channels    map[string]*discordgo.Channel
	threads     map[string]*discordgo.Channel
	messages    map[string][]*discordgo.Message
	faults      []*FaultRule
	requests    []RecordedRequest
	initialSeed *SeedConfig
	handler     http.Handler
}

// New constructs a new mock Discord Server.
func New(opts ...Option) *Server {
	s := &Server{
		botUser: &discordgo.User{
			ID:       defaultBotUserID,
			Username: defaultBotName,
			Bot:      true,
		},
		now:      time.Now,
		channels: make(map[string]*discordgo.Channel),
		threads:  make(map[string]*discordgo.Channel),
		messages: make(map[string][]*discordgo.Message),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.handler = s.routes()
	return s
}

// NewTestServer creates a mock Discord Server wrapped in an httptest.Server
// whose lifecycle is tied to t.Cleanup.
func NewTestServer(t testing.TB, opts ...Option) (*Server, *httptest.Server) {
	t.Helper()
	srv := New(opts...)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return srv, ts
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// SetNow updates the server's clock function.
func (s *Server) SetNow(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

// SetInitialSeed stores a SeedConfig that Reset will re-apply and applies it now.
func (s *Server) SetInitialSeed(seed *SeedConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initialSeed = cloneSeedConfig(seed)
	return s.applySeedLocked(seed)
}

// AddChannel adds or replaces a parent guild channel.
func (s *Server) AddChannel(id, name string) *discordgo.Channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.upsertChannelLocked(SeedChannel{ID: id, GuildID: defaultGuildID, Name: name})
	return cloneChannel(ch)
}

// AddThread seeds an active or archived thread under an existing or new parent channel.
func (s *Server) AddThread(spec SeedThread) (*discordgo.Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	th, err := s.addThreadLocked(spec)
	if err != nil {
		return nil, err
	}
	return cloneChannel(th), nil
}

// AddMessage seeds a message in an existing channel or thread.
func (s *Server) AddMessage(spec SeedMessage) (*discordgo.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msg, err := s.addMessageLocked(spec)
	if err != nil {
		return nil, err
	}
	return cloneMessage(msg), nil
}

// Messages returns copies of all messages in channelID in chronological order
// (oldest first).
func (s *Server) Messages(channelID string) []*discordgo.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedMessagesAscLocked(channelID)
}

// Threads returns copies of all threads (active and archived) belonging to parentID.
func (s *Server) Threads(parentID string) []*discordgo.Channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*discordgo.Channel, 0)
	for _, th := range s.threads {
		if parentID == "" || th.ParentID == parentID {
			out = append(out, cloneChannel(th))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return compareSnowflakesAsc(out[i].ID, out[j].ID)
	})
	return out
}

// Requests returns a snapshot of recorded Discord REST requests.
func (s *Server) Requests() []RecordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RecordedRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

// AddFault appends a fault-injection rule evaluated against Discord REST requests.
func (s *Server) AddFault(rule FaultRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := rule
	if r.Remaining <= 0 {
		r.unlimited = true
	}
	s.faults = append(s.faults, &r)
}

// ClearFaults removes all active fault-injection rules.
func (s *Server) ClearFaults() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = nil
}

// Reset clears mutable threads, messages, recorded requests, and fault rules.
// If an initial SeedConfig was configured, it is re-applied; otherwise existing
// parent channels are preserved.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threads = make(map[string]*discordgo.Channel)
	s.messages = make(map[string][]*discordgo.Message)
	s.requests = nil
	s.faults = nil
	s.seq = 0
	if s.initialSeed != nil {
		s.channels = make(map[string]*discordgo.Channel)
		_ = s.applySeedLocked(s.initialSeed)
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Health check for Kubernetes / Tilt probes.
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	// Discord REST API routes (v9 and v10).
	mux.HandleFunc("GET /api/{version}/users/@me", s.handleGetCurrentUser)
	mux.HandleFunc("GET /api/{version}/channels/{channelID}", s.handleGetChannel)
	mux.HandleFunc("GET /api/{version}/channels/{channelID}/threads/active", s.handleListActiveThreads)
	mux.HandleFunc("GET /api/{version}/channels/{channelID}/threads/archived/public", s.handleListArchivedThreads)
	mux.HandleFunc("POST /api/{version}/channels/{channelID}/threads", s.handleCreateThread)
	mux.HandleFunc("GET /api/{version}/channels/{channelID}/messages", s.handleListMessages)
	mux.HandleFunc("POST /api/{version}/channels/{channelID}/messages", s.handleCreateMessage)

	// Local dev & test-control routes.
	mux.HandleFunc("GET /_mock/state", s.handleControlState)
	mux.HandleFunc("GET /_mock/messages/{channelID}", s.handleControlMessages)
	mux.HandleFunc("POST /_mock/channels", s.handleControlCreateChannel)
	mux.HandleFunc("POST /_mock/threads", s.handleControlCreateThread)
	mux.HandleFunc("POST /_mock/messages", s.handleControlCreateMessage)
	mux.HandleFunc("POST /_mock/reset", s.handleControlReset)

	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) preflightDiscord(w http.ResponseWriter, r *http.Request) bool {
	version := r.PathValue("version")
	if version != "v9" && version != "v10" {
		writeDiscordError(w, http.StatusNotFound, 0, "404: Not Found")
		return false
	}

	s.mu.Lock()
	s.requests = append(s.requests, RecordedRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Time:   s.now().UTC(),
	})

	// Check bot token authentication first.
	expectedToken := s.botToken
	s.mu.Unlock()

	if expectedToken != "" {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(authHeader, "Bot ") || strings.TrimPrefix(authHeader, "Bot ") != expectedToken {
			writeDiscordError(w, http.StatusUnauthorized, 0, "401: Unauthorized")
			return false
		}
	}

	// Evaluate fault rules outside the lock during any injected delay.
	fault := s.matchFault(r.Method, r.URL.Path)
	if fault != nil {
		if fault.Delay > 0 {
			timer := time.NewTimer(fault.Delay)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
		if fault.StatusCode != 0 {
			if fault.StatusCode == http.StatusTooManyRequests {
				retryAfter := fault.RetryAfter
				if retryAfter <= 0 {
					retryAfter = 0.02
				}
				body := fault.Body
				if body == "" {
					payload, _ := json.Marshal(map[string]any{
						"message":     "You are being rate limited.",
						"retry_after": retryAfter,
						"global":      false,
					})
					body = string(payload)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", strconv.FormatFloat(retryAfter, 'f', -1, 64))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, body)
				return false
			}
			body := fault.Body
			if body == "" {
				payload, _ := json.Marshal(map[string]any{
					"message": fmt.Sprintf("mock injected HTTP %d", fault.StatusCode),
					"code":    0,
				})
				body = string(payload)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(fault.StatusCode)
			_, _ = io.WriteString(w, body)
			return false
		}
	}

	return true
}

func (s *Server) matchFault(method, path string) *FaultRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rule := range s.faults {
		if !rule.unlimited && rule.Remaining <= 0 {
			continue
		}
		if rule.Method != "" && rule.Method != method {
			continue
		}
		if rule.PathPrefix != "" && !strings.HasPrefix(path, rule.PathPrefix) {
			continue
		}
		if rule.PathSuffix != "" && !strings.HasSuffix(path, rule.PathSuffix) {
			continue
		}
		if !rule.unlimited {
			rule.Remaining--
		}
		matched := *rule
		return &matched
	}
	return nil
}

func (s *Server) handleGetCurrentUser(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}

	s.mu.Lock()
	user := *s.botUser
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, &user)
}

func (s *Server) handleGetChannel(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	s.mu.Lock()
	ch := s.findChannelOrThreadLocked(channelID)
	var out *discordgo.Channel
	if ch != nil {
		out = cloneChannel(ch)
	}
	s.mu.Unlock()

	if out == nil {
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleListActiveThreads(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	s.mu.Lock()
	if _, ok := s.channels[channelID]; !ok {
		s.mu.Unlock()
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}
	active := make([]*discordgo.Channel, 0)
	for _, th := range s.threads {
		if th.ParentID != channelID {
			continue
		}
		if th.ThreadMetadata != nil && th.ThreadMetadata.Archived {
			continue
		}
		active = append(active, cloneChannel(th))
	}
	s.mu.Unlock()

	sort.Slice(active, func(i, j int) bool {
		return compareSnowflakesDesc(active[i].ID, active[j].ID)
	})

	writeJSON(w, http.StatusOK, &discordgo.ThreadsList{
		Threads: active,
		Members: []*discordgo.ThreadMember{},
		HasMore: false,
	})
}

func (s *Server) handleListArchivedThreads(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	limit := defaultPageLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > maxPageLimit {
			writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body: limit")
			return
		}
		limit = parsed
	}

	var before *time.Time
	if rawBefore := strings.TrimSpace(r.URL.Query().Get("before")); rawBefore != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawBefore)
		if err != nil {
			writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body: before")
			return
		}
		before = &parsed
	}

	s.mu.Lock()
	if _, ok := s.channels[channelID]; !ok {
		s.mu.Unlock()
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}

	archived := make([]*discordgo.Channel, 0)
	for _, th := range s.threads {
		if th.ParentID != channelID {
			continue
		}
		if th.ThreadMetadata == nil || !th.ThreadMetadata.Archived {
			continue
		}
		if before != nil && !th.ThreadMetadata.ArchiveTimestamp.Before(*before) {
			continue
		}
		archived = append(archived, cloneChannel(th))
	}
	s.mu.Unlock()

	sort.Slice(archived, func(i, j int) bool {
		ti := archived[i].ThreadMetadata.ArchiveTimestamp
		tj := archived[j].ThreadMetadata.ArchiveTimestamp
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return compareSnowflakesDesc(archived[i].ID, archived[j].ID)
	})

	hasMore := len(archived) > limit
	if hasMore {
		archived = archived[:limit]
	}

	writeJSON(w, http.StatusOK, &discordgo.ThreadsList{
		Threads: archived,
		Members: []*discordgo.ThreadMember{},
		HasMore: hasMore,
	})
}

func (s *Server) handleCreateThread(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	var req discordgo.ThreadStart
	if err := json.NewDecoder(io.LimitReader(r.Body, maxControlBodyLen)).Decode(&req); err != nil {
		writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body: name is required")
		return
	}

	s.mu.Lock()
	parent, ok := s.channels[channelID]
	if !ok {
		s.mu.Unlock()
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}

	typ := req.Type
	if typ == 0 {
		typ = discordgo.ChannelTypeGuildPublicThread
	}
	autoArchive := req.AutoArchiveDuration
	if autoArchive == 0 {
		autoArchive = 1440
	}

	now := s.now().UTC()
	id := s.nextSnowflakeLocked(now)
	th := &discordgo.Channel{
		ID:       id,
		GuildID:  parent.GuildID,
		ParentID: channelID,
		Name:     name,
		Type:     typ,
		ThreadMetadata: &discordgo.ThreadMetadata{
			Archived:            false,
			AutoArchiveDuration: autoArchive,
			ArchiveTimestamp:    now,
		},
	}
	s.threads[id] = th
	out := cloneChannel(th)
	s.mu.Unlock()

	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	limit := defaultPageLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > maxPageLimit {
			writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body: limit")
			return
		}
		limit = parsed
	}
	beforeID := strings.TrimSpace(r.URL.Query().Get("before"))
	afterID := strings.TrimSpace(r.URL.Query().Get("after"))

	s.mu.Lock()
	if s.findChannelOrThreadLocked(channelID) == nil {
		s.mu.Unlock()
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}

	src := s.messages[channelID]
	filtered := make([]*discordgo.Message, 0, len(src))
	for _, m := range src {
		if beforeID != "" && !compareSnowflakesAsc(m.ID, beforeID) {
			continue
		}
		if afterID != "" && !compareSnowflakesDesc(m.ID, afterID) {
			continue
		}
		filtered = append(filtered, cloneMessage(m))
	}
	s.mu.Unlock()

	// Discord returns channel messages newest-first (descending snowflake order).
	sort.Slice(filtered, func(i, j int) bool {
		return compareSnowflakesDesc(filtered[i].ID, filtered[j].ID)
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}

	writeJSON(w, http.StatusOK, filtered)
}

func (s *Server) handleCreateMessage(w http.ResponseWriter, r *http.Request) {
	if !s.preflightDiscord(w, r) {
		return
	}
	channelID := r.PathValue("channelID")

	var req discordgo.MessageSend
	if err := json.NewDecoder(io.LimitReader(r.Body, maxControlBodyLen)).Decode(&req); err != nil {
		writeDiscordError(w, http.StatusBadRequest, 50035, "Invalid Form Body")
		return
	}

	s.mu.Lock()
	target := s.findChannelOrThreadLocked(channelID)
	if target == nil {
		s.mu.Unlock()
		writeDiscordError(w, http.StatusNotFound, 10003, "Unknown Channel")
		return
	}

	now := s.now().UTC()
	id := s.nextSnowflakeLocked(now)
	author := *s.botUser
	msg := &discordgo.Message{
		ID:        id,
		ChannelID: channelID,
		GuildID:   target.GuildID,
		Content:   req.Content,
		Timestamp: now,
		Author:    &author,
	}
	if req.Reference != nil {
		refCopy := *req.Reference
		msg.MessageReference = &refCopy
	}
	s.messages[channelID] = append(s.messages[channelID], msg)
	target.LastMessageID = id
	out := cloneMessage(msg)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, out)
}

// --- Control HTTP API (/_mock/*) ---

type controlStateResponse struct {
	BotUser      *discordgo.User                 `json:"bot_user"`
	Channels     []*discordgo.Channel            `json:"channels"`
	Threads      []*discordgo.Channel            `json:"threads"`
	Messages     map[string][]*discordgo.Message `json:"messages"`
	RequestCount int                             `json:"request_count"`
}

func (s *Server) handleControlState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	botUser := *s.botUser

	channels := make([]*discordgo.Channel, 0, len(s.channels))
	for _, ch := range s.channels {
		channels = append(channels, cloneChannel(ch))
	}
	sort.Slice(channels, func(i, j int) bool { return compareSnowflakesAsc(channels[i].ID, channels[j].ID) })

	threads := make([]*discordgo.Channel, 0, len(s.threads))
	for _, th := range s.threads {
		threads = append(threads, cloneChannel(th))
	}
	sort.Slice(threads, func(i, j int) bool { return compareSnowflakesAsc(threads[i].ID, threads[j].ID) })

	messages := make(map[string][]*discordgo.Message, len(s.messages))
	for chID := range s.messages {
		messages[chID] = s.sortedMessagesAscLocked(chID)
	}
	reqCount := len(s.requests)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, controlStateResponse{
		BotUser:      &botUser,
		Channels:     channels,
		Threads:      threads,
		Messages:     messages,
		RequestCount: reqCount,
	})
}

func (s *Server) handleControlMessages(w http.ResponseWriter, r *http.Request) {
	channelID := r.PathValue("channelID")
	s.mu.Lock()
	exists := s.findChannelOrThreadLocked(channelID) != nil
	msgs := s.sortedMessagesAscLocked(channelID)
	s.mu.Unlock()

	if !exists {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "channel not found"})
		return
	}
	writeJSON(w, http.StatusOK, msgs)
}

func (s *Server) handleControlCreateChannel(w http.ResponseWriter, r *http.Request) {
	var spec SeedChannel
	if err := decodeControlJSON(r, &spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(spec.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}

	s.mu.Lock()
	ch := s.upsertChannelLocked(spec)
	out := cloneChannel(ch)
	s.mu.Unlock()

	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleControlCreateThread(w http.ResponseWriter, r *http.Request) {
	var spec SeedThread
	if err := decodeControlJSON(r, &spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	th, err := s.AddThread(spec)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, th)
}

func (s *Server) handleControlCreateMessage(w http.ResponseWriter, r *http.Request) {
	var spec SeedMessage
	if err := decodeControlJSON(r, &spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	msg, err := s.AddMessage(spec)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}

func (s *Server) handleControlReset(w http.ResponseWriter, r *http.Request) {
	s.Reset()
	writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

// --- Internal state helpers (caller holds s.mu) ---

func (s *Server) nextSnowflakeLocked(t time.Time) string {
	s.seq++
	return SnowflakeForTime(t, s.seq)
}

func (s *Server) findChannelOrThreadLocked(id string) *discordgo.Channel {
	if ch, ok := s.channels[id]; ok {
		return ch
	}
	if th, ok := s.threads[id]; ok {
		return th
	}
	return nil
}

func (s *Server) upsertChannelLocked(spec SeedChannel) *discordgo.Channel {
	guildID := strings.TrimSpace(spec.GuildID)
	if guildID == "" {
		guildID = defaultGuildID
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = "wordle"
	}
	ch := &discordgo.Channel{
		ID:      strings.TrimSpace(spec.ID),
		GuildID: guildID,
		Name:    name,
		Type:    discordgo.ChannelTypeGuildText,
	}
	s.channels[ch.ID] = ch
	return ch
}

func (s *Server) addThreadLocked(spec SeedThread) (*discordgo.Channel, error) {
	parentID := strings.TrimSpace(spec.ParentID)
	if parentID == "" {
		return nil, errors.New("parent_id is required")
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	parent, ok := s.channels[parentID]
	if !ok {
		return nil, fmt.Errorf("parent channel %q not found", parentID)
	}

	createdAt := s.now().UTC()
	if !spec.CreatedAt.IsZero() {
		createdAt = spec.CreatedAt.UTC()
	}

	id := strings.TrimSpace(spec.ID)
	if id == "" {
		id = s.nextSnowflakeLocked(createdAt)
	}

	archiveTS := createdAt
	if !spec.ArchiveTimestamp.IsZero() {
		archiveTS = spec.ArchiveTimestamp.UTC()
	}

	autoArchive := spec.AutoArchiveDuration
	if autoArchive == 0 {
		autoArchive = 1440
	}

	th := &discordgo.Channel{
		ID:       id,
		GuildID:  parent.GuildID,
		ParentID: parentID,
		Name:     name,
		Type:     discordgo.ChannelTypeGuildPublicThread,
		ThreadMetadata: &discordgo.ThreadMetadata{
			Archived:            spec.Archived,
			AutoArchiveDuration: autoArchive,
			ArchiveTimestamp:    archiveTS,
		},
	}
	s.threads[id] = th
	return th, nil
}

func (s *Server) addMessageLocked(spec SeedMessage) (*discordgo.Message, error) {
	channelID := strings.TrimSpace(spec.ChannelID)
	if channelID == "" {
		return nil, errors.New("channel_id is required")
	}
	target := s.findChannelOrThreadLocked(channelID)
	if target == nil {
		return nil, fmt.Errorf("channel or thread %q not found", channelID)
	}

	ts := s.now().UTC()
	if !spec.Timestamp.IsZero() {
		ts = spec.Timestamp.UTC()
	}

	id := strings.TrimSpace(spec.ID)
	if id == "" {
		id = s.nextSnowflakeLocked(ts)
	}

	authorID := strings.TrimSpace(spec.AuthorID)
	authorName := strings.TrimSpace(spec.AuthorUsername)
	isBot := spec.AuthorBot
	if authorID == "" {
		authorID = s.botUser.ID
		if authorName == "" {
			authorName = s.botUser.Username
		}
		isBot = s.botUser.Bot
	} else if authorName == "" {
		authorName = "user-" + authorID
	}

	msg := &discordgo.Message{
		ID:        id,
		ChannelID: channelID,
		GuildID:   target.GuildID,
		Content:   spec.Content,
		Timestamp: ts,
		Author: &discordgo.User{
			ID:       authorID,
			Username: authorName,
			Bot:      isBot,
		},
	}
	if replyID := strings.TrimSpace(spec.ReplyToMessageID); replyID != "" {
		msg.MessageReference = &discordgo.MessageReference{
			MessageID: replyID,
			ChannelID: channelID,
			GuildID:   target.GuildID,
		}
	}

	s.messages[channelID] = append(s.messages[channelID], msg)
	target.LastMessageID = id
	return msg, nil
}

func (s *Server) sortedMessagesAscLocked(channelID string) []*discordgo.Message {
	src := s.messages[channelID]
	out := make([]*discordgo.Message, 0, len(src))
	for _, m := range src {
		out = append(out, cloneMessage(m))
	}
	sort.Slice(out, func(i, j int) bool {
		return compareSnowflakesAsc(out[i].ID, out[j].ID)
	})
	return out
}

func normalizeToken(token string) string {
	token = strings.TrimSpace(token)
	return strings.TrimPrefix(token, "Bot ")
}

func compareSnowflakesAsc(a, b string) bool {
	ai, aErr := strconv.ParseUint(a, 10, 64)
	bi, bErr := strconv.ParseUint(b, 10, 64)
	if aErr == nil && bErr == nil {
		return ai < bi
	}
	return a < b
}

func compareSnowflakesDesc(a, b string) bool {
	ai, aErr := strconv.ParseUint(a, 10, 64)
	bi, bErr := strconv.ParseUint(b, 10, 64)
	if aErr == nil && bErr == nil {
		return ai > bi
	}
	return a > b
}

func cloneChannel(ch *discordgo.Channel) *discordgo.Channel {
	if ch == nil {
		return nil
	}
	cp := *ch
	if ch.ThreadMetadata != nil {
		tm := *ch.ThreadMetadata
		cp.ThreadMetadata = &tm
	}
	return &cp
}

func cloneMessage(m *discordgo.Message) *discordgo.Message {
	if m == nil {
		return nil
	}
	cp := *m
	if m.Author != nil {
		a := *m.Author
		cp.Author = &a
	}
	if m.MessageReference != nil {
		ref := *m.MessageReference
		cp.MessageReference = &ref
	}
	return &cp
}

func decodeControlJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("request body is required")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxControlBodyLen))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func writeDiscordError(w http.ResponseWriter, status, code int, message string) {
	writeJSON(w, status, map[string]any{
		"message": message,
		"code":    code,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "{\"message\":\"internal error\"}\n")
		return
	}
	payload = append(payload, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}
