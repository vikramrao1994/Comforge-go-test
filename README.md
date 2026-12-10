# HookRelay

**A self-hosted webhook relay.** HookRelay receives webhooks, verifies and
stores them durably, and delivers them to one or more HTTP destinations,
with retries, a full delivery history, and one-click replay when something
goes wrong.

![HookRelay overview](docs/screenshots/overview.png)

Webhooks fail quietly. A deploy restarts your receiver, a partner's endpoint
times out, or a bug returns `500` for an hour, and events are lost unless
every sender retries well and every receiver is perfect. HookRelay sits in
between. Providers send to HookRelay, which acknowledges quickly after the
event is safely stored. It then takes care of fan-out, backoff, isolation
between slow and healthy destinations, and an audit trail you can search and
replay from.

- **Single binary + PostgreSQL.** No message broker, Redis or Kubernetes.
- **Durable by design.** The event and its scheduled deliveries are committed
  in one transaction before the `202` response. Restarts and crashes lose
  nothing.
- **Safe to expose.** Per-source HMAC signatures, idempotency keys, SSRF
  protection that defeats DNS rebinding, encrypted secrets, and CSRF-protected
  sessions.

## Features

| | |
|---|---|
| **Sources** | Unique ingestion URLs; HookRelay-style (timestamped) or GitHub-style HMAC signatures; secret rotation with an optional grace period; idempotency keys; enable/disable |
| **Destinations** | Fan out to many endpoints; custom (encrypted) headers; per-destination timeout, retry policy and concurrency limit; a signed test request; 7-day success, failure and latency statistics |
| **Delivery engine** | Concurrent workers; exponential backoff with jitter and `Retry-After`; leases with crash recovery; graceful shutdown; at-least-once semantics with stable event and delivery IDs |
| **History** | Search events by payload text, event ID or idempotency key; filter by source, destination, status and date; inspect every attempt's status, duration, sanitized error and response |
| **Replay** | Replay a delivery, replay an event to any destination, or replay all failed deliveries in bulk. History is never rewritten, and replays are linked and labelled |
| **Dashboard** | Server-rendered with htmx; responsive; keyboard accessible; light and dark themes; confirmation dialogs; loading, empty and error states |
| **Operations** | REST API with OpenAPI 3.1; Prometheus metrics (queue depth, backlog age, latency, workers); `/healthz` and `/readyz`; structured logs with request and event correlation |

<table>
<tr><td><img src="docs/screenshots/deliveries.png" alt="Deliveries list with status tabs and filters"></td><td><img src="docs/screenshots/source.png" alt="Source detail with ingestion URL and integration examples"></td></tr>
<tr><td><img src="docs/screenshots/destination.png" alt="Destination statistics and configuration"></td><td><img src="docs/screenshots/overview-dark.png" alt="Overview in dark mode"></td></tr>
</table>

## Quick start

Requirements: Docker with Compose.

```bash
git clone https://github.com/vikramrao1994/Comforge-go-test.git hookrelay && cd hookrelay
docker compose up -d --build          # PostgreSQL, HookRelay and a sample receiver
docker compose exec hookrelay hookrelay demo   # create demo source/destinations and send 25 signed webhooks
```

Open **http://localhost:8080** and sign in as `admin@example.com` with the
password `hookrelay-dev-password`. You'll see the events arrive. Deliveries
to *Demo receiver* succeed, mostly on the first try; the receiver fails 10%
of requests at random so you can watch retries. Deliveries to *Demo flaky
receiver* fail on purpose, so you can try **Deliveries → Failed → Replay**.

To send your own webhook, open a source and copy one of the curl, Node.js,
Python or Go snippets, or run:

```bash
docker compose run --rm --entrypoint sample-producer receiver \
  -url http://hookrelay:8080/in/<token> -secret whsec_… -n 5
```

The Compose file is for local development. It uses a fixed development
encryption key and an explicit SSRF exception for its own Docker network. For
production, see [deployment](docs/operations.md).

## How it works

```mermaid
sequenceDiagram
  participant P as Provider
  participant H as HookRelay
  participant DB as PostgreSQL
  participant D as Destination
  P->>H: POST /in/{token} (signed, Idempotency-Key)
  H->>H: verify signature · size · rate limit
  H->>DB: BEGIN; insert event + deliveries; NOTIFY; COMMIT
  H-->>P: 202 {"event_id": "evt_…"}
  DB-->>H: NOTIFY wakes a worker
  H->>DB: claim (FOR UPDATE SKIP LOCKED, lease)
  H->>D: POST + X-HookRelay-Signature, Event-Id, Attempt
  D-->>H: 503
  H->>DB: record attempt; retry in 10s ± jitter
  H->>D: POST (attempt 2)
  D-->>H: 200
  H->>DB: record attempt; succeeded
```

Delivery is **at-least-once**, so receivers should deduplicate on
`X-HookRelay-Event-Id`. See [delivery lifecycle](docs/delivery.md).

## Documentation

| | |
|---|---|
| [Architecture](docs/architecture.md) | Components, request paths, package layering, decision records |
| [Webhook integration](docs/webhooks.md) | Sending to HookRelay; verifying HookRelay's signatures (Go, Node.js, Python) |
| [Delivery, retries and replay](docs/delivery.md) | States, retry policy, isolation, crash recovery, consumer guidance |
| [REST API](docs/api.md) | Authentication and examples; full spec at `/api/openapi.yaml` |
| [Database schema](docs/database.md) | ER diagram, constraints, transaction boundaries, retention |
| [Security](docs/security.md) | Threat mitigations and a production checklist |
| [Configuration](docs/configuration.md) | Every environment variable and CLI command |
| [Deployment and operations](docs/operations.md) | Container deployment, migrations, backups, metrics, troubleshooting |
| [Dashboard design](docs/design.md) | Visual system and screen specifications |

## Development

Requirements: Go 1.27+, Docker, and Node.js 22.18+ (for the Comforge
architecture check only).

```bash
make help        # list targets
make test        # unit tests (no database needed)
make test-db     # all tests, including integration and end-to-end, with -race (starts a throwaway Postgres)
make vet         # go vet + staticcheck
make architecture  # Comforge layering policy (comforge.architecture.json)
make vuln        # govulncheck + npm audit
make check       # everything CI runs
make run         # run locally against .env (copy .env.example)
```

```
cmd/hookrelay           server and CLI
cmd/sample-producer     demo sender
cmd/sample-receiver     demo destination (verifies signatures, deduplicates, simulates failures)
internal/app            composition root: wiring, routes, health, metrics, shutdown
internal/http/…         ingest, REST API, dashboard (templates + htmx), middleware
internal/service        use cases + authorization
internal/delivery       workers, recovery, retention
internal/store          PostgreSQL queries + embedded migrations
internal/domain         types and pure rules
internal/platform/…     SSRF-safe client, signatures, encryption, metrics, …
docs/                   documentation and decision records
```

This repository uses [Comforge](https://comforge.dev) as its engineering
infrastructure:

- `comforge.architecture.json` enforces the package layering in CI. For
  example, only `internal/store` may talk to the database, and test helpers
  never reach production code.
- Decision records in `docs/decisions/` are indexed for
  `npx comforge knowledge search`.
- `comforge.config.json` defines the validation commands.
- `.claude/skills/` gives coding agents the same context.

## License

[Apache License 2.0](LICENSE)
