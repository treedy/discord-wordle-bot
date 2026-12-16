# Embedded Zero-Dependency Admin Web UI

The `serve` HTTP server embeds a vanilla HTML/CSS/JS admin dashboard via `//go:embed` (`web/`), rendered as a single self-contained HTML response at `GET /` with `web/app.css` and `web/app.js` inlined. Inlining assets and resolving API calls against a normalized trailing-slash `window.location.pathname` ensures the UI works at `/`, behind subpath reverse proxies with a trailing slash (`/bot/`), and behind subpath reverse proxies without a trailing slash (`/bot`). The server injects only non-secret bot timezone and clock metadata (`timezone`, `today`, `today_title`, `server_now_ms`) so the browser can keep bot-local dates current across midnight without new API endpoints.

## Considered Options

- **Separate SPA toolchain (Vite/React/TypeScript)**: Rejected to avoid adding Node.js build stages to `Dockerfile`, `Tiltfile`, and local test loops for a small internal admin interface.
- **Server-rendered `html/template` + HTMX**: Rejected because it would require parallel HTML-fragment endpoints rather than exercising the existing JSON API directly.
- **Separate `/ui/app.css` and `/ui/app.js` endpoints**: Rejected because subpath reverse proxies serving `/bot` without a trailing slash cause browsers to resolve relative asset links to `/ui/*` instead of `/bot/ui/*`.
- **Self-contained embedded vanilla HTML/CSS/JS via `//go:embed` (chosen)**: Keeps the repository a single static Go binary (`CGO_ENABLED=0`) with zero external frontend dependencies, no new public API endpoints, and reliable subpath proxy behavior.

## Consequences

- Frontend source remains separated cleanly in `web/` (`index.html`, `app.css`, `app.js`) and compiles directly into the Go binary; no extra build step is required.
- Because the UI inherits the unauthenticated server model ([ADR 0001](0001-unauthenticated-http-api.md)), it must only be exposed behind a private network or authenticating reverse proxy.
- Mutating Discord actions (`POST /threads`, `POST /reminders`, `POST /stats/reports`), Tracked user removal (`DELETE /users/{id}`), and disabling `config.json` fallback by saving only one of multiple fallback users require explicit confirmation dialogs in the UI; a bulk import action lets admins migrate all `tracked_user_ids` from `config.json` into SQLite without dropping anyone.
