package main

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strings"
	"time"
)

//go:embed web/index.html web/app.css web/app.js
var adminUIFS embed.FS

var (
	adminUITemplate = template.Must(template.ParseFS(adminUIFS, "web/index.html"))
	adminUICSS      = mustLoadInlineAsset("web/app.css", "</style>")
	adminUIJS       = mustLoadInlineAsset("web/app.js", "</script>")
)

func mustLoadInlineAsset(assetPath, forbiddenClosingTag string) string {
	raw, err := adminUIFS.ReadFile(assetPath)
	if err != nil {
		panic("missing embedded admin UI asset " + assetPath + ": " + err.Error())
	}
	content := string(raw)
	if strings.Contains(strings.ToLower(content), strings.ToLower(forbiddenClosingTag)) {
		panic("embedded admin UI asset " + assetPath + " contains forbidden tag " + forbiddenClosingTag)
	}
	return content
}

type adminUIData struct {
	Timezone           string
	Today              string
	TodayTitle         string
	ServerNowUnixMilli int64
	InlineStyle        template.HTML
	InlineScript       template.HTML
}

func (s *apiServer) handleAdminUI(w http.ResponseWriter, r *http.Request) {
	loc := time.UTC
	timezone := "UTC"
	if s.cfg != nil {
		if s.cfg.Location != nil {
			loc = s.cfg.Location
		}
		if s.cfg.Timezone != "" {
			timezone = s.cfg.Timezone
		}
	}

	now := s.now()
	today := currentDay(now, loc)
	data := adminUIData{
		Timezone:           timezone,
		Today:              today.Format(scanDateLayout),
		TodayTitle:         threadTitle(today),
		ServerNowUnixMilli: now.UnixMilli(),
		InlineStyle:        template.HTML("<style>\n" + adminUICSS + "\n</style>"),
		InlineScript:       template.HTML("<script>\n" + adminUIJS + "\n</script>"),
	}

	var buf bytes.Buffer
	if err := adminUITemplate.Execute(&buf, data); err != nil {
		s.errorLogger.Printf("render admin UI: %v", err)
		writeError(w, http.StatusInternalServerError, "failed to render admin UI")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
