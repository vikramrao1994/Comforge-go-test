# Configuration reference

All settings are environment variables. Invalid values stop startup with a
message that names the variable. Durations use Go syntax (`30s`, `5m`,
`2h`). See [`.env.example`](../.env.example).

| Variable | Default | Description |
|---|---|---|
| `HOOKRELAY_DATABASE_URL` | **required** | PostgreSQL URL, e.g. `postgres://user:pass@host:5432/db?sslmode=require` |
| `HOOKRELAY_ENCRYPTION_KEYS` | **required** | Comma-separated base64 32-byte keys. The first encrypts; all are tried for decryption. Generate one with `openssl rand -base64 32` or `hookrelay gen-key` |
| `HOOKRELAY_BASE_URL` | `http://localhost:8080` | Public URL. Used for ingestion URLs and the CSRF origin check; `https` enables `Secure` cookies and HSTS |
| `HOOKRELAY_HTTP_ADDR` | `:8080` | Listen address |
| `HOOKRELAY_ENV` | `production` | `production` or `development` (informational; it never relaxes security) |
| `HOOKRELAY_AUTO_MIGRATE` | `true` | Apply migrations at startup |
| `HOOKRELAY_DB_MAX_CONNS` | `20` | Connection pool size. Plan for at least `WORKERS` + HTTP concurrency + 2 |
| `HOOKRELAY_ADMIN_EMAIL` / `HOOKRELAY_ADMIN_PASSWORD` | — | Create the first admin when no users exist (set both or neither) |
| `HOOKRELAY_COOKIE_SECURE` | `true` when `BASE_URL` is https | Override the cookie `Secure` flag |
| `HOOKRELAY_SESSION_TTL` | `24h` | Absolute session lifetime |
| `HOOKRELAY_SESSION_IDLE_TIMEOUT` | `2h` | Sign out after this much inactivity |
| `HOOKRELAY_WORKERS` | `8` | Delivery workers per process (1–256) |
| `HOOKRELAY_POLL_INTERVAL` | `1s` | Fallback polling interval when no notification arrives (≥ 100ms) |
| `HOOKRELAY_MAX_BODY_BYTES` | `1048576` | Maximum ingested payload |
| `HOOKRELAY_MAX_RESPONSE_BYTES` | `65536` | Maximum destination response read per attempt (4 KB of it is stored) |
| `HOOKRELAY_RETENTION_DAYS` | `30` | Delete finished events older than this (`0` keeps everything) |
| `HOOKRELAY_SIGNATURE_TOLERANCE` | `5m` | Allowed clock skew for timestamped signatures |
| `HOOKRELAY_RATE_LIMIT_INGEST_RPS` / `_BURST` | `50` / `100` | Per-source ingestion limit (`0` disables) |
| `HOOKRELAY_RATE_LIMIT_API_RPS` / `_BURST` | `20` / `60` | Per-client-IP REST API limit |
| `HOOKRELAY_RATE_LIMIT_LOGIN_RPS` / `_BURST` | `0.1` / `5` | Per-client-IP login attempts |
| `HOOKRELAY_SSRF_ALLOW_CIDRS` | empty | Explicit exceptions to SSRF blocking, e.g. `10.20.0.0/16,192.168.5.7` |
| `HOOKRELAY_TRUSTED_PROXIES` | empty | CIDRs whose `X-Forwarded-For` is trusted |
| `HOOKRELAY_METRICS_TOKEN` | empty | If set, `/metrics` requires `Authorization: Bearer <token>` |
| `HOOKRELAY_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `HOOKRELAY_LOG_FORMAT` | `json` | `json` or `text` |
| `HOOKRELAY_SHUTDOWN_TIMEOUT` | `30s` | Grace period for in-flight HTTP requests and deliveries |

Rate limits are per process. With N instances, the effective limit is N×.

Per-destination settings (timeout, retry policy, concurrency, headers) are
set in the dashboard or API. See [delivery.md](delivery.md).

## CLI

```
hookrelay serve                     # default: server + workers
hookrelay migrate                   # apply migrations and exit
hookrelay user create --email a@b.c [--name N] [--role admin|viewer]
                                    # password from HOOKRELAY_NEW_PASSWORD or stdin
hookrelay demo [--events 25] [--receiver URL]
                                    # demo sources/destinations + signed sample events
hookrelay healthcheck               # used by the container HEALTHCHECK
hookrelay gen-key                   # print a new encryption key
hookrelay version
```
