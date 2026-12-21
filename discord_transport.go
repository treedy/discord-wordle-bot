package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/bwmarrin/discordgo"
)

const discordAPIBaseURLEnv = "DISCORD_API_BASE_URL"

type discordBaseURLRoundTripper struct {
	baseURL *url.URL
	base    http.RoundTripper
}

func (t discordBaseURLRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if req == nil || req.URL == nil || !isDiscordAPIHost(req.URL.Hostname()) {
		return base.RoundTrip(req)
	}

	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = t.baseURL.Scheme
	cloned.URL.Host = t.baseURL.Host
	cloned.Host = t.baseURL.Host

	if prefix := strings.TrimRight(t.baseURL.Path, "/"); prefix != "" {
		cloned.URL.Path = prefix + cloned.URL.Path
		if cloned.URL.RawPath != "" {
			cloned.URL.RawPath = prefix + cloned.URL.RawPath
		}
	}

	return base.RoundTrip(cloned)
}

func isDiscordAPIHost(host string) bool {
	return strings.EqualFold(strings.TrimSpace(host), "discord.com")
}

func parseDiscordAPIBaseURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s %q: %w", discordAPIBaseURLEnv, raw, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("invalid %s %q: scheme must be http or https", discordAPIBaseURLEnv, raw)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("invalid %s %q: host is required", discordAPIBaseURLEnv, raw)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid %s %q: query and fragment are not allowed", discordAPIBaseURLEnv, raw)
	}
	return parsed, nil
}

func applyDiscordAPIBaseURL(dg *discordgo.Session, rawBaseURL string) error {
	baseURL, err := parseDiscordAPIBaseURL(rawBaseURL)
	if err != nil {
		return err
	}
	if baseURL == nil || dg == nil {
		return nil
	}

	var clientCopy http.Client
	if dg.Client != nil {
		clientCopy = *dg.Client
	}
	clientCopy.Transport = discordBaseURLRoundTripper{
		baseURL: baseURL,
		base:    clientCopy.Transport,
	}
	dg.Client = &clientCopy
	return nil
}

func defaultNewDiscordSession(botToken string) (*discordgo.Session, error) {
	rawBaseURL := strings.TrimSpace(os.Getenv(discordAPIBaseURLEnv))
	if _, err := parseDiscordAPIBaseURL(rawBaseURL); err != nil {
		return nil, err
	}

	dg, err := discordgo.New("Bot " + botToken)
	if err != nil {
		return nil, err
	}
	if err := applyDiscordAPIBaseURL(dg, rawBaseURL); err != nil {
		return nil, err
	}
	return dg, nil
}
