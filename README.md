# Discord Wordle Notifier (Go)

A small command-line tool that checks a configured channel for an active daily thread (title like "Apr 25") and posts a reminder into the thread for tracked users who haven't posted a message starting with "Wordle" or "Scoredle".

Quick start

1. Copy `config.sample.json` to `config.json` and fill in `bot_token`, `channel_id`, `starter_prompt`, `tracked_user_ids`, and `timezone` (for example `America/New_York`).
2. Build the program:

```bash
go build -o discord-wordle-bot ./
```

3. Run from cron or manually:

Create today's thread if it doesn't exist:

```bash
./discord-wordle-bot create-thread --config config.json
```

Send reminders for missing users in today's thread:

```bash
./discord-wordle-bot send-reminders --config config.json
```

Scan a specific day's thread history and persist results into SQLite (`wordle_history.db` by default):

```bash
./discord-wordle-bot scan-history --config config.json --date 2026-04-18
./discord-wordle-bot scan-history --config config.json --date 2026-04-18 --db-path /data/wordle_history.db
```

Generate a stats report from stored history. By default `report-stats` writes to stdout and posts to the configured parent Discord channel; use `--output stdout`, `--output discord`, or `--output both` to choose destinations:

```bash
./discord-wordle-bot report-stats --config config.json --period daily --date 2026-04-18
./discord-wordle-bot report-stats --config config.json --period weekly --date 2026-04-18 --output stdout
./discord-wordle-bot report-stats --config config.json --period monthly --date 2026-04-18 --output discord

Manage tracked users (new):

Add a user to the persistent `users` table (creates or updates display name). Flags: `--id` (Discord user ID), `--name` (display name), and optional `--db-path` to point at a different SQLite file.

```bash
./discord-wordle-bot add-user --id 123456789012345678 --name "Alice"
./discord-wordle-bot add-user --id 012345678901234567 --name "Bob" --db-path /data/wordle_history.db
```

Stop tracking a user with `remove-user`. It deletes the row from the `users` table but keeps their submission history. An unknown ID exits non-zero. If the ID is still in `tracked_user_ids` in `config.json`, a warning is logged because that list is the fallback when no users are stored.

```bash
./discord-wordle-bot remove-user --id 123456789012345678
```

When running the other commands (`send-reminders`, `scan-history`, `report-stats`), the program now loads the list of tracked users from the `users` table in the configured (or `--db-path`) SQLite database. If the table is empty the CLI will fall back to the `tracked_user_ids` list in `config.json` for compatibility.
```

**Note** about `--date`: the `--date` value (required, format `YYYY-MM-DD`) selects the reference date for the report and is interpreted in the `timezone` configured in `config.json`.
- `--period daily`: report covers the single calendar day specified by `--date`.
- `--period weekly`: report covers the week containing `--date`, starting on Sunday and ending the following Sunday (start inclusive, end exclusive).
- `--period monthly`: report covers the calendar month containing `--date` (from the 1st to the 1st of the next month).
- `--period yearly`: report covers the calendar year containing `--date`.

The report title shows the provided `--date` as the reference date for the period.

Show help and usage:

```bash
./discord-wordle-bot help
```

Start the REST HTTP server (single-instance, unauthenticated; deploy behind a private network or authenticating reverse proxy):

```bash
./discord-wordle-bot serve --config config.json --db-path wordle_history.db --addr :8080
```

HTTP endpoints (all JSON uses `snake_case`, strict request decoding with a 1 MiB body limit, and `{"error":"..."}` on errors). Opening `http://localhost:8080/` in a browser loads an embedded admin web UI for all endpoints (using relative API paths so it also works behind subpath reverse proxies):

| Method & Path                    | Action                                                                           | Success Status                                                                       |
|----------------------------------|----------------------------------------------------------------------------------|--------------------------------------------------------------------------------------|
| `GET /`                          | Self-contained embedded admin web UI (works at `/` or subpath proxies)           | `200 OK`                                                                             |
| `POST /threads`                  | Create today's thread if missing                                                 | `201 Created` (created) / `200 OK` (already exists)                                  |
| `POST /reminders`                | Send reminder for missing tracked users in today's thread                        | `201 Created` (`sent`) / `200 OK` (`skipped_complete` or `skipped_already_reminded`) |
| `PUT /history/{date}`            | Scan a day's (`YYYY-MM-DD`) thread history into SQLite                           | `200 OK`                                                                             |
| `GET /stats?period=...&date=...` | Compute period stats (`daily`, `weekly`, `monthly`, `yearly`) and rendered table | `200 OK`                                                                             |
| `POST /stats/reports`            | Compute stats from `{"period","date"}` and post the report to Discord            | `201 Created`                                                                        |
| `GET /users`                     | List tracked users stored in SQLite plus config fallback status                  | `200 OK`                                                                             |
| `PUT /users/{id}`                | Upsert tracked user with `{"display_name":"..."}`                                | `200 OK`                                                                             |
| `DELETE /users/{id}`             | Remove tracked user (retains submission history)                                 | `200 OK`                                                                             |
| `GET /healthz`                   | Process liveness check                                                           | `200 OK`                                                                             |
| `GET /readyz`                    | SQLite readiness check                                                           | `200 OK` / `503 Service Unavailable`                                                 |

Error status mapping: `400` validation/JSON errors, `404` unknown route or missing thread/user, `405` unsupported method, `408` client canceled, `409` ambiguous history threads, `413` body exceeds 1 MiB, `502` Discord API failures, `500` database/internal errors, `503` database not ready, `504` request timeout (55s deadline).

Example requests:

```bash
curl -X POST http://localhost:8080/threads
curl -X POST http://localhost:8080/reminders
curl -X PUT  http://localhost:8080/history/2026-04-18
curl         "http://localhost:8080/stats?period=weekly&date=2026-04-18"
curl -X POST http://localhost:8080/stats/reports -H 'Content-Type: application/json' -d '{"period":"weekly","date":"2026-04-18"}'
curl         http://localhost:8080/users
curl -X PUT  http://localhost:8080/users/123456789012345678 -H 'Content-Type: application/json' -d '{"display_name":"Alice"}'
curl -X DELETE http://localhost:8080/users/123456789012345678
```

4. (Optional) Build and run with Docker

Build the image:

```bash
docker build -t discord-wordle-bot .
```

Run the container (mount your local `config.json` over the container config) and pass a subcommand:

```bash
docker run --rm -v "$PWD/config.json":/app/config.json discord-wordle-bot create-thread --config /app/config.json
docker run --rm -v "$PWD/config.json":/app/config.json discord-wordle-bot send-reminders --config /app/config.json
docker run --rm -v "$PWD/config.json":/app/config.json discord-wordle-bot scan-history --config /app/config.json --date 2026-04-18
docker run --rm -v "$PWD/config.json":/app/config.json discord-wordle-bot report-stats --config /app/config.json --period daily --date 2026-04-18
```

The CLI exits with status `0` when it completes normally (including when there is nothing to post), `2` for configuration errors, and `1` for Discord/API runtime failures. It logs the resolved thread date and action taken so cron output is operationally useful.

5. (Optional) Local Kubernetes development with Tilt

> This didn't work with Podman (at least not without many work-arounds that made the configuration Podman-specific)

With a local Kubernetes cluster and [Tilt](https://tilt.dev/) installed, copy `config.sample.json` to `config.json` (fill in `bot_token` and `channel_id`) and run:

```bash
tilt up
```

Tilt builds the Docker image from `Dockerfile`, applies `k8s/deployment.yaml`, populates `discord-wordle-bot-secret` from `config.json` (falling back to `k8s/discord-wordle-bot-secret.yaml` with a warning if `config.json` is absent), forwards the HTTP API to `http://localhost:8080`, and runs `go test ./...` on code changes. `k8s/cronjobs.yaml` is excluded from local dev.

Optional Tiltfile flags (pass after `--`):
- `--config-file=<path>`: Path to the local JSON config used for `discord-wordle-bot-secret` (default: `config.json`).
- `--skip-secret`: Do not apply `discord-wordle-bot-secret` (use an existing cluster secret).
- `--port=<port>`: Local port forwarded to container port `8080` (default: `8080`).
- `--mock-discord`: Deploy the in-repo mock Discord REST server (`k8s/mock-discord.yaml`), set `DISCORD_API_BASE_URL=http://mock-discord:8081` on the bot server, and auto-generate a matching mock `config.json` Secret (unless `--config-file` or `--skip-secret` is passed).
- `--mock-discord-port=<port>`: Local port forwarded to `mock-discord` port `8081` when `--mock-discord` is enabled (default: `8081`).
- `--registry=<registry>`: Target container registry (or registry/namespace, e.g. `ghcr.io/<owner>`, `localhost:5001`, `docker.io/<user>`) for the manual `push-image` task. Falls back to `IMAGE_REGISTRY`.
- `--image-tag=<tag>`: Override the tag pushed by `push-image` (default: `YYYY-MM-DD-<short-git-sha>` in UTC). Falls back to `IMAGE_TAG`.

Example:

```bash
tilt up -- --config-file=dev-config.json --port=9090
tilt up -- --mock-discord

# Run both
DISCORD_API_BASE_URL=http://127.0.0.1:8081 tilt up -- --config-file=./dev-config.json --mock-discord
```

Pushing the container image from Tilt:

The Tiltfile includes a manual `push-image` resource (`auto_init=False`, `TRIGGER_MODE_MANUAL`) that builds `Dockerfile` (defaulting to `--platform linux/amd64` to match the `GOARCH=amd64` binary) and pushes `<registry>/discord-wordle-bot:<tag>`. Running `tilt up` without a registry still works normally; registry validation runs only when `push-image` is triggered.

- Authenticate Docker to your target registry if required (not needed for the local kind registry `localhost:5001` created by `./kind-with-registry.sh`):

```bash
docker login ghcr.io
```

- Start Tilt with a target registry via `--registry` or `IMAGE_REGISTRY` (and optional `--image-tag` / `IMAGE_TAG` override):

```bash
tilt up -- --registry=ghcr.io/<owner>
# Or via environment variable:
IMAGE_REGISTRY=ghcr.io/<owner> tilt up
# Or with an explicit tag override:
tilt up -- --registry=ghcr.io/<owner> --image-tag=2026-12-22-01
```

- Trigger the push from the Tilt UI (click the trigger button on `push-image`) or from the CLI:

```bash
tilt trigger push-image
```

By default, the tag is computed dynamically at trigger time in `YYYY-MM-DD-<short-git-sha>` format (UTC date + short `HEAD` commit SHA, or a unique UTC timestamp+PID fallback when Git is unavailable), so new commits during a `tilt up` session automatically receive an updated tag. Pushing the same commit again on the same day overwrites that tag unless you pass `--image-tag` / `IMAGE_TAG`. When complete, the task prints the full pushed image reference (for example, `Pushed image: ghcr.io/<owner>/discord-wordle-bot:2026-12-22-a1b2c3d`). You can also invoke `./scripts/push-image.sh --registry <registry> [--tag <tag>]` directly outside of Tilt.

Seeding the local test database from Tilt:

The Tiltfile includes two manual database tasks (`auto_init=False`, `TRIGGER_MODE_MANUAL`) so `tilt up` never modifies your database automatically. Both read `timezone` from `/app/config.json` inside the running `discord-wordle-bot-server` pod (falling back to `America/New_York`) and run `sqlite3` (`PRAGMA busy_timeout=5000` inside `BEGIN IMMEDIATE ... COMMIT` over WAL mode) without restarting the pod to populate 5 fake Tracked users (`123456789012345678`, `234567890123456789`, `345678901234567890`, `456789012345678901`, `567890123456789012`) and a deterministic 45-day rolling window of Submissions (scores `1`–`6`, `X/6`, and missing `-1`) and Reminders ending today:

- `seed-db`: insert-only mode (`ON CONFLICT DO NOTHING`), preserving any existing users, submissions, or reminders.
- `seed-db-reset`: reset mode (`--reset`), deleting all rows from `submissions`, `reminders`, and `users` and reinserting the fresh 45-day test dataset in a single transaction.

- Trigger from the Tilt UI (click the trigger button on `seed-db` or `seed-db-reset`) or from the CLI:

```bash
tilt trigger seed-db
tilt trigger seed-db-reset
```

You can also invoke `./scripts/seed-db.sh` directly (pass `--reset` to wipe and reseed, or run `./scripts/seed-db.sh --help` for `--namespace`, `--deployment`, `--db-path`, `--timezone`, `--today`, and `--print-sql` options).

6. Testing & Local Mock Discord Server

Run all unit and integration tests (including the in-process mock Discord HTTP server tests and compiled-binary smoke test; use `-short` to skip the binary build), plus the shell script tests:

```bash
go test ./...
go test -race ./...
./scripts/push-image_test.sh
./scripts/seed-db_test.sh
```

You can also run the standalone mock Discord REST server locally and point any bot CLI command or `serve` at it via `DISCORD_API_BASE_URL`:

```bash
go run ./cmd/mock-discord --addr :8081 --bot-token mock-dev-bot-token --channel-id 100000000000000001
DISCORD_API_BASE_URL=http://127.0.0.1:8081 ./discord-wordle-bot serve --config config.json --addr :8080
```

Mock server flags (`--addr`, `--bot-token`, `--channel-id`, `--channel-name`, `--seed`) also accept `MOCK_DISCORD_*` environment variables. Control routes on the mock server support inspecting and seeding state during local development:
- `GET /_mock/state` — inspect channels, threads, messages, and request count
- `GET /_mock/messages/{channelID}` — list messages in a channel or thread (chronological order)
- `POST /_mock/channels` — create/upsert a parent channel
- `POST /_mock/threads` — seed an active or archived thread (generates a real snowflake from `created_at` if `id` is omitted)
- `POST /_mock/messages` — seed a user or bot message (including replies via `reply_to_message_id`)
- `POST /_mock/reset` — reset mutable threads/messages back to initial seed state
