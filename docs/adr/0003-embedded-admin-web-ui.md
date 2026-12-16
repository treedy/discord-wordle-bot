# Embedded Zero-Dependency Admin Web UI

The `serve` HTTP server embeds a vanilla HTML/CSS/JS admin dashboard via `//go:embed` (`web/`), served at `GET /` alongside its assets at `/ui/app.css` and `/ui/app.js`. The UI calls the existing JSON endpoints using relative paths so it works both at `/` and behind subpath reverse proxies, while injecting only non-secret bot timezone/date metadata (`timezone`, `today`, `today_title`) into the rendered HTML page.

## Considered Options

- **Separate SPA toolchain (Vite/React/TypeScript)**: Rejected to avoid adding Node.js build stages to `Dockerfile`, `Tiltfile`, and local test loops for a small internal admin interface.
- **Server-rendered `html/template` + HTMX**: Rejected because it would require parallel HTML-fragment endpoints rather than exercising the existing JSON API directly.
- **Embedded vanilla HTML/CSS/JS via `//go:embed` (chosen)**: Keeps the repository a single static Go binary (`CGO_ENABLED=0`) with zero external frontend dependencies and no new public API endpoints.

## Consequences

- Frontend changes in `web/` compile directly into the Go binary; no extra build step is required.
- Because the UI inherits the unauthenticated server model ([ADR 0001](0001-unauthenticated-http-api.md)), it must only be exposed behind a private network or authenticating reverse proxy.
- Mutating Discord actions (`POST /threads`, `POST /reminders`, `POST /stats/reports`) and Tracked user removal (`DELETE /users/{id}`) require explicit confirmation dialogs in the UI to prevent accidental posts or removals.
