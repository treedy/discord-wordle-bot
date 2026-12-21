# Local Mock Discord Server for Integration Testing

Integration tests and local development against Discord use an in-repo pure-Go mock Discord REST server (`internal/mockdiscord`, with standalone binary `cmd/mock-discord`) paired with an optional `DISCORD_API_BASE_URL` environment variable that wraps each `discordgo.Session` HTTP transport with a host-rewriting `http.RoundTripper`. This exercises the real `discordgo` client (request serialization, auth headers, pagination, rate-limit retries, and context timeouts) without hitting live Discord, mutating `discordgo` globals, changing `config.json`, or adding non-Go runtime dependencies.

## Considered Options

- **`glideapps/fake-discord`**: Rejected because it is missing 5 of the 6 Discord REST endpoints the bot uses (no thread endpoints and no `GET /channels/{id}/messages`), only accepts OAuth `Bearer` tokens on `GET /users/@me` (rejecting `Bot` auth), generates non-snowflake IDs (`msg-1`, incompatible with `discordgo.SnowflakeTimestamp`), hardcodes `/api/v10/`, and introduces a Node/TypeScript/Fling/Cloudflare D1 stack that conflicts with the single-binary Go repository model ([ADR 0003](0003-embedded-admin-web-ui.md)).
- **`elliotwms/fakediscord`**: Rejected as-is because although it is written in Go with real snowflakes, it does not implement any thread endpoints (`/threads`, `/threads/active`, `/threads/archived/public`) or `GET /channels/{id}/messages` list pagination.
- **`ewohltman/discordgo-mock`**: Rejected because it is an in-process `http.RoundTripper` rather than a local HTTP server, lacks all thread routes, ignores message pagination parameters, and emits non-snowflake IDs.
- **`spacebarchat/server`**: Rejected as unnecessary operational overhead (full TypeScript Discord backend + database migrations) that complicates deterministic seeding of archived **Daily threads** and historical timestamps.
- **In-repo pure-Go mock Discord HTTP server + `DISCORD_API_BASE_URL` transport override (chosen)**: Implements the exact 6 REST endpoints (`/api/v9/` and `/api/v10/`) with real timestamp-encoded snowflakes, message and archived-thread pagination, `Bot` token validation, programmable fault injection (429/5xx/delays), and `/_mock/*` control endpoints. Runs in-process via `httptest.Server` during `go test ./...` and as an opt-in standalone/Kubernetes dev service (`cmd/mock-discord`, `tilt up -- --mock-discord`).

## Consequences

- `go test ./...` runs unit tests, in-process integration tests, and a compiled-binary smoke test with zero external services or network access.
- `config.json` remains unchanged ([ADR 0001](0001-unauthenticated-http-api.md)); invalid `DISCORD_API_BASE_URL` values fail fast at session creation rather than falling back to `discord.com`.
- Production `Dockerfile` and `k8s/deployment.yaml` remain untouched; `Dockerfile.mock-discord` and `k8s/mock-discord.yaml` are dev-only assets wired dynamically by `Tiltfile` when `--mock-discord` is passed.
- Whenever the bot adopts new `discordgo` REST endpoints, matching handlers must be added to `internal/mockdiscord`.
