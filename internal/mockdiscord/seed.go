package mockdiscord

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// SeedConfig defines initial channels, threads, messages, and bot identity
// loaded at startup or re-applied on /_mock/reset.
type SeedConfig struct {
	BotToken string        `json:"bot_token,omitempty"`
	BotUser  *SeedBotUser  `json:"bot_user,omitempty"`
	Channels []SeedChannel `json:"channels,omitempty"`
	Threads  []SeedThread  `json:"threads,omitempty"`
	Messages []SeedMessage `json:"messages,omitempty"`
}

// SeedBotUser configures the mock bot user identity.
type SeedBotUser struct {
	ID       string `json:"id"`
	Username string `json:"username,omitempty"`
}

// SeedChannel configures a parent guild text channel.
type SeedChannel struct {
	ID      string `json:"id"`
	GuildID string `json:"guild_id,omitempty"`
	Name    string `json:"name,omitempty"`
}

// SeedThread configures an active or archived thread in a parent channel.
type SeedThread struct {
	ID                  string    `json:"id,omitempty"`
	ParentID            string    `json:"parent_id"`
	Name                string    `json:"name"`
	CreatedAt           time.Time `json:"created_at,omitempty"`
	Archived            bool      `json:"archived,omitempty"`
	ArchiveTimestamp    time.Time `json:"archive_timestamp,omitempty"`
	AutoArchiveDuration int       `json:"auto_archive_duration,omitempty"`
}

// SeedMessage configures a message inside a channel or thread.
type SeedMessage struct {
	ID               string    `json:"id,omitempty"`
	ChannelID        string    `json:"channel_id"`
	AuthorID         string    `json:"author_id,omitempty"`
	AuthorUsername   string    `json:"author_username,omitempty"`
	AuthorBot        bool      `json:"author_bot,omitempty"`
	Content          string    `json:"content"`
	Timestamp        time.Time `json:"timestamp,omitempty"`
	ReplyToMessageID string    `json:"reply_to_message_id,omitempty"`
}

// LoadSeedFile reads and validates a JSON seed configuration from disk.
func LoadSeedFile(path string) (*SeedConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read seed file: %w", err)
	}
	var cfg SeedConfig
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode seed file: %w", err)
	}
	return &cfg, nil
}

func (s *Server) applySeedLocked(seed *SeedConfig) error {
	if seed == nil {
		return nil
	}
	if tok := normalizeToken(seed.BotToken); tok != "" {
		s.botToken = tok
	}
	if seed.BotUser != nil && strings.TrimSpace(seed.BotUser.ID) != "" {
		username := strings.TrimSpace(seed.BotUser.Username)
		if username == "" {
			username = defaultBotName
		}
		s.botUser = &discordgo.User{
			ID:       strings.TrimSpace(seed.BotUser.ID),
			Username: username,
			Bot:      true,
		}
	}
	for _, ch := range seed.Channels {
		if strings.TrimSpace(ch.ID) == "" {
			return fmt.Errorf("seed channel id is required")
		}
		s.upsertChannelLocked(ch)
	}
	for _, th := range seed.Threads {
		if _, err := s.addThreadLocked(th); err != nil {
			return fmt.Errorf("seed thread %q: %w", th.Name, err)
		}
	}
	for _, msg := range seed.Messages {
		if _, err := s.addMessageLocked(msg); err != nil {
			return fmt.Errorf("seed message in channel %q: %w", msg.ChannelID, err)
		}
	}
	return nil
}

func cloneSeedConfig(seed *SeedConfig) *SeedConfig {
	if seed == nil {
		return nil
	}
	cp := *seed
	if seed.BotUser != nil {
		u := *seed.BotUser
		cp.BotUser = &u
	}
	if len(seed.Channels) > 0 {
		cp.Channels = append([]SeedChannel(nil), seed.Channels...)
	}
	if len(seed.Threads) > 0 {
		cp.Threads = append([]SeedThread(nil), seed.Threads...)
	}
	if len(seed.Messages) > 0 {
		cp.Messages = append([]SeedMessage(nil), seed.Messages...)
	}
	return &cp
}
