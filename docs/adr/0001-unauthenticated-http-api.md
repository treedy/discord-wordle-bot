# Unauthenticated HTTP API

The `serve` HTTP API ships without built-in authentication and assumes deployment behind a private/cluster-internal network or authenticating reverse proxy. Adding auth inside the bot would duplicate perimeter controls already provided by the hosting environment while complicating cron/internal callers.

## Considered Options

- **Static bearer token in config/env**: Rejected to keep `config.json` unchanged and avoid managing an extra shared secret for cluster-internal traffic.
- **No built-in auth (chosen)**: Keeps the server minimal; access control is enforced at the network or reverse-proxy boundary.

## Consequences

- The server must never be exposed directly to untrusted networks without an authenticating proxy or network policy in front of it.
