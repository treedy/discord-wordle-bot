# Single-Instance HTTP Server

The `serve` command runs synchronous handlers backed by a local SQLite database (WAL mode) and an in-process mutex around mutating Discord operations (`POST /threads`, `POST /reminders`). This avoids external infrastructure (distributed locks, job queues, client-server DBs) while preventing duplicate daily threads or reminders under concurrent HTTP requests.

## Considered Options

- **External database and distributed lock / async queue**: Rejected as unnecessary operational overhead for a low-traffic Discord bot.
- **Single-instance synchronous server with in-process mutex + SQLite WAL (chosen)**: Simple to operate and preserves exact parity with the CLI.

## Consequences

- `serve` must be deployed as a single replica; running multiple replicas concurrently against Discord or a shared SQLite file risks duplicate posts and lock contention.
- Long paginated Discord operations (`PUT /history/{date}`) hold the HTTP request open until completion (bounded by a 55s per-request context deadline propagated to pagination/Discord HTTP calls, server write timeout, and Discord client timeout).
