# Deployment and operations

## Deploy

HookRelay is one container plus PostgreSQL 14 or later (CI tests 18). It
needs no Kubernetes, broker or cloud-specific service.

```bash
docker build --target runtime --build-arg VERSION=1.0.0 -t hookrelay:1.0.0 .

docker run -d --name hookrelay -p 8080:8080 --restart unless-stopped \
  -e HOOKRELAY_DATABASE_URL='postgres://hookrelay:…@db.internal:5432/hookrelay?sslmode=require' \
  -e HOOKRELAY_ENCRYPTION_KEYS="$(cat /secure/hookrelay.key)" \
  -e HOOKRELAY_BASE_URL=https://hooks.example.com \
  -e HOOKRELAY_ADMIN_EMAIL=ops@example.com -e HOOKRELAY_ADMIN_PASSWORD='…' \
  hookrelay:1.0.0
```

- Put a TLS-terminating reverse proxy (Caddy, nginx, a cloud load balancer)
  in front of it, and set `HOOKRELAY_TRUSTED_PROXIES` to the proxy's address
  range.
- The container runs as a non-root user (UID 65532) in a distroless image. It
  writes nothing to disk, so `--read-only` works.
- Health checks: the image has a `HEALTHCHECK` (`hookrelay healthcheck` →
  `/healthz`). Point load balancers at `/readyz`, which fails when the
  database is unreachable, migrations are pending, workers have stalled, or
  shutdown has begun.
- Stop with `SIGTERM` and allow at least `HOOKRELAY_SHUTDOWN_TIMEOUT`
  (default 30 s). Docker's default 10 s stop timeout can be raised with
  `--stop-timeout 40`.
- **Scaling:** run more replicas against the same database. Claims use
  `SKIP LOCKED`, so replicas share the work safely. Rate limits are per
  replica. Size `HOOKRELAY_DB_MAX_CONNS` so that replicas × pool fits within
  PostgreSQL's `max_connections`.

## Migrations

Migrations are embedded in the binary and applied at startup under an
advisory lock, so starting several replicas at once is safe. To migrate
before a rollout instead, run
`docker run --rm … hookrelay:NEW migrate` and set `HOOKRELAY_AUTO_MIGRATE=false`
on the app. A binary refuses to run against a newer schema than it knows,
so take a backup before upgrading. To roll back across a migration, restore
that backup, or roll forward with a fix.

## Backup and recovery

All state lives in PostgreSQL. Back it up the way you back up any important
database:

- **Logical:** `pg_dump -Fc hookrelay > hookrelay-$(date +%F).dump`, and
  restore with `pg_restore -d hookrelay --clean hookrelay-….dump`.
- **Point-in-time:** WAL archiving or your provider's PITR, which is
  recommended for production.
- **Back up the encryption key separately.** A database backup without its key
  is not recoverable for secrets: every source and destination would need its
  secret rotated and its headers re-entered.

After a restore, start HookRelay normally. Deliveries that were `pending`,
`retrying` or `processing` at backup time are recovered and attempted. This
is at-least-once, so destinations may see repeats.

**Key rotation:** set `HOOKRELAY_ENCRYPTION_KEYS=NEW,OLD` and restart. New
secrets are encrypted with `NEW`, and existing ones still decrypt with
`OLD`. Rotating each source and destination secret re-encrypts it with the
new key. Keep `OLD` until every secret has been rotated.

## Observability

- **Logs:** structured JSON (`log/slog`) on stderr. Every HTTP request is
  logged with `request_id` (also returned as `X-Request-Id` and accepted
  from upstream), route, status, duration and client IP. Delivery logs
  carry `event_id`, `delivery_id`, `destination_id` and `attempt`, so you
  can follow one webhook end to end. Secrets are redacted.
- **Metrics:** `GET /metrics` in Prometheus format:

| Metric | Type | Use |
|---|---|---|
| `hookrelay_ingest_requests_total{result}` | counter | accepted, duplicate, bad_signature, too_large, rate_limited, … |
| `hookrelay_deliveries_completed_total{outcome}` | counter | succeeded / retrying / failed transitions |
| `hookrelay_delivery_attempts_total{result}` | counter | 2xx, 4xx, 5xx, network_error |
| `hookrelay_delivery_attempt_duration_seconds{result}` | histogram | destination latency |
| `hookrelay_queue_depth{status}` | gauge | pending, retrying, processing |
| `hookrelay_queue_oldest_due_seconds` | gauge | **backlog age**: alert if it keeps growing |
| `hookrelay_workers_busy` / `hookrelay_workers` | gauge | worker utilization |
| `hookrelay_deliveries_recovered_total` | counter | leases recovered after crashes |
| `hookrelay_http_requests_total{route,code}`, `hookrelay_http_request_duration_seconds{route}` | counter / histogram | API, dashboard, ingest |
| `hookrelay_db_connections{state}` | gauge | pool usage |

Suggested alerts: `hookrelay_queue_oldest_due_seconds > 300`; the failed rate
`rate(hookrelay_deliveries_completed_total{outcome="failed"}[15m])` rising;
`/readyz` failing; `hookrelay_deliveries_recovered_total` increasing, which
means processes are being killed mid-request.

## Troubleshooting

| Symptom | Likely cause → fix |
|---|---|
| Sender gets `401 signature verification failed` | Wrong secret, signing the parsed rather than the raw body, a clock skewed more than 5 min (`hookrelay` mode), or the wrong mode or header name. The log line `rejected webhook with invalid signature` includes the reason (missing, malformed, expired or mismatch) |
| Sender gets `404 unknown source` | Wrong ingestion URL. Copy it from the source page |
| Events arrive but nothing is delivered | The source has no linked **enabled** destinations (the event page says so). Link one, then replay the event to it |
| Deliveries stay `pending` | The destination is disabled, or workers aren't running (`/readyz` shows `workers: not polling`), or the destination is at its `max_in_flight` limit behind slow requests |
| `blocked by SSRF protection` | The URL resolves to a private or reserved address. Use a public address, or add an explicit `HOOKRELAY_SSRF_ALLOW_CIDRS` entry |
| `redirect not followed (HTTP 301)` | Update the destination URL to the final location (often `http` → `https` or a trailing slash) |
| `timed out after 10s` | Raise the destination timeout, or have the receiver acknowledge quickly and process asynchronously |
| Many `retrying` deliveries for one destination | It is failing. Check the attempt timeline for status codes and response bodies. Retries back off automatically; replay once it's fixed |
| `cannot decrypt destination credentials` | `HOOKRELAY_ENCRYPTION_KEYS` no longer contains the key that encrypted them. Restore the old key in the list |
| `database not reachable yet; retrying` at startup | PostgreSQL isn't ready or the URL is wrong. Startup retries for 2 minutes |
| Dashboard form fails with "form token is missing or expired" | The session expired, or the page was opened from another origin. Reload and try again. If you are behind a proxy, check that `HOOKRELAY_BASE_URL` matches the public URL |
| Any error page or API problem response | It includes a `request_id`. Search the logs for it |
