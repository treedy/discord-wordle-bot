package main

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"time"
)

//go:embed web/index.html web/app.css web/app.js
var adminUIFS embed.FS

var adminUITemplate = template.Must(template.ParseFS(adminUIFS, "web/index.html"))

type adminUIData struct {
	Timezone   string
	Today      string
	TodayTitle string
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

	today := currentDay(s.now(), loc)
	data := adminUIData{
		Timezone:   timezone,
		Today:      today.Format(scanDateLayout),
		TodayTitle: threadTitle(today),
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

func (s *apiServer) handleAdminUIAsset(assetPath, contentType string) http.HandlerFunc {
	content, err := adminUIFS.ReadFile(assetPath)
	if err != nil {
		panic("missing embedded admin UI asset " + assetPath + ": " + err.Error())
	}

	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	}
}
