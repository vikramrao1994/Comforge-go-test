# Architecture

HookRelay is a single Go binary backed by PostgreSQL. One process serves
ingestion, the REST API and the dashboard, and runs the delivery workers.
Several instances can share one database: claims are safe across processes.

```mermaid
flowchart LR
  P[Webhook provider] -- "POST /in/{token}<br/>signed" --> I
  subgraph HookRelay process
    I[Ingestion handler] --> S[Services]
    A[REST API /api/v1] --> S
    D[Dashboard<br/>templates + htmx] --> S
    S --> ST[(Store)]
    E[Delivery engine<br/>N workers · reaper · retention] --> ST
    E --> O[SSRF-safe sender]
  end
  ST <--> PG[(PostgreSQL)]
  PG -. "LISTEN/NOTIFY<br/>wake-ups" .-> E
  O -- "POST + X-HookRelay-Signature" --> R[Destinations]
```

## Request paths

1. **Ingest.** `POST /in/{token}` first checks the per-source rate limit and
   the body size. It then verifies the signature in constant time, and inserts
   the event plus one `pending` delivery per enabled, linked destination in a
   single transaction. That transaction also calls `pg_notify`, which is sent
   only on commit. The handler returns `202 {"event_id": …}`. If the
   idempotency key was used before, it returns `200` with the original event
   ID and writes nothing.
2. **Deliver.** Idle workers wake on the notification, or on their poll
   interval as a fallback. A worker claims one due delivery with
   `FOR UPDATE SKIP LOCKED`, sets `processing` with a lease (`locked_by`,
   `locked_until`), and commits. It then makes the HTTP request with no
   transaction open. Finally it writes the attempt and the next state in one
   transaction, guarded by `locked_by` and `attempt_count`. See
   [delivery.md](delivery.md).
3. **Recover.** Every 15 seconds the reaper requeues deliveries whose lease
   expired, for example because a process was killed mid-request, and records
   the interrupted attempt.
4. **Retain.** Hourly, events older than `HOOKRELAY_RETENTION_DAYS` are
   deleted in batches, provided all their deliveries are finished. Expired
   sessions are deleted at the same time.

## Packages and layering

The layering is enforced by Comforge (`comforge.architecture.json`, which
runs in CI). Dependencies point inward:

```mermaid
flowchart TD
  cmd --> app
  app --> http & delivery & service & store & config
  http["http/{ingest,api,web,httpx}"] --> service
  delivery --> service & store
  service --> store
  store --> domain
  service & delivery & http & config --> platform
  platform["platform/{ssrf,signature,secretbox,outbound,metrics,…}"]
```

| Package | Responsibility |
|---|---|
| `cmd/hookrelay` | Entry point: `serve`, `migrate`, `user create`, `demo`, `healthcheck`, `gen-key` |
| `internal/app` | Composition root: wiring, routes, health, metrics, graceful shutdown |
| `internal/http/ingest` | Public ingestion endpoint |
| `internal/http/api` | REST API and OpenAPI spec (`openapi.yaml`) |
| `internal/http/web` | Dashboard handlers, templates, static assets (all embedded) |
| `internal/http/httpx` | Middleware: request IDs, access logs, security headers, CSRF and origin checks, problem responses |
| `internal/service` | Use cases, with authorization checks in every method |
| `internal/delivery` | Workers, lease reaper, retention |
| `internal/store` | PostgreSQL queries and embedded migrations (the only database user) |
| `internal/domain` | Types, validation, retry policy, state transitions (pure) |
| `internal/platform/*` | Self-contained libraries: SSRF-safe client, HMAC signatures, AES-GCM secret box, Argon2id, metrics, rate limiting, redaction |

## Design decisions

The decision records in [`decisions/`](decisions/) explain the significant
choices and the alternatives that were rejected. Each one is indexed by
Comforge (`npx comforge knowledge search "<topic>"`):

- [0001 PostgreSQL is the delivery queue](decisions/0001-postgres-as-the-delivery-queue.md)
- [0002 Server-rendered dashboard with htmx](decisions/0002-server-rendered-dashboard-with-htmx.md)
- [0003 SSRF protection at dial time](decisions/0003-ssrf-protection-at-dial-time.md)
- [0004 Authentication and authorization](decisions/0004-authentication-and-authorization.md)
- [0005 At-least-once delivery and replays](decisions/0005-at-least-once-delivery-and-replays.md)
- [0006 Minimal dependencies](decisions/0006-minimal-dependencies.md)

The dashboard's visual system and screen designs are in [design.md](design.md).
