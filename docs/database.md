# Database schema

The schema is defined in version-controlled SQL migrations under
`internal/store/migrations/`, which are embedded in the binary. Migrations run
at startup (`HOOKRELAY_AUTO_MIGRATE=true`, the default) or with
`hookrelay migrate`. Each migration runs in a transaction under a
PostgreSQL advisory lock, so concurrent starters are safe. A binary refuses
to start against a schema newer than it knows.

```mermaid
erDiagram
  users ||--o{ sessions : has
  users ||--o{ api_tokens : owns
  users |o--o{ replays : requested
  sources ||--o{ source_destinations : routes
  destinations ||--o{ source_destinations : receives
  sources ||--o{ events : receives
  events ||--o{ deliveries : "fans out to"
  destinations ||--o{ deliveries : targets
  deliveries ||--o{ delivery_attempts : records
  events ||--o{ replays : "replayed via"
  replays |o--o| deliveries : creates
  deliveries |o--o{ deliveries : "replay_of"
```

| Table | Purpose | Notable constraints and indexes |
|---|---|---|
| `users` | Administrative users (`admin`/`viewer`) | unique `lower(email)` |
| `sessions` | Dashboard sessions (SHA-256 of the token, CSRF token, expiry) | unique `token_hash`; index on `expires_at` |
| `api_tokens` | Hashed API tokens with scope and expiry | unique `token_hash` |
| `sources` | Ingestion endpoints | unique `ingest_token`; unique `lower(name)`; encrypted current and previous secret |
| `destinations` | HTTP endpoints and their delivery policy | CHECK bounds on timeout, attempts, backoff, concurrency; encrypted headers and secret |
| `source_destinations` | Many-to-many routing | composite PK; index on `destination_id` |
| `events` | Received payloads and redacted headers | **partial unique `(source_id, idempotency_key)`**; indexes on `(source_id, received_at)` and `received_at` |
| `deliveries` | One event → one destination; the work queue | CHECKs tie `status` to lease, due time and completion columns; **partial index on `next_attempt_at` where pending or retrying** (the queue); partial index on `locked_until` where processing (recovery) |
| `delivery_attempts` | Every HTTP attempt: status, duration, sanitized error and response | unique `(delivery_id, attempt_number)` |
| `replays` | Who replayed what, when and why | FK to event, destination and original delivery |
| `schema_migrations` | Applied migration versions | |

## Transaction boundaries

| Operation | One transaction |
|---|---|
| Ingest | insert event (`ON CONFLICT DO NOTHING` for idempotency) + insert all deliveries + `pg_notify` |
| Claim | `SELECT … FOR UPDATE SKIP LOCKED` + mark `processing` with a lease |
| Complete | guarded `UPDATE` of the delivery + `INSERT` of the attempt (both or neither) |
| Recover | lock expired leases + record interrupted attempts + requeue or fail |
| Replay | insert the `replays` row + the new delivery + `pg_notify` |
| Source/destination save | row + routing links |
| Password change | new hash + revoke other sessions |

No transaction is held open during an outbound HTTP request.

## Timestamps and retention

Every table has `created_at`. Mutable rows also have `updated_at`, and
deliveries have `completed_at`. All timestamps are `timestamptz`.
`HOOKRELAY_RETENTION_DAYS` (default 30, `0` disables it) controls an hourly
job. It deletes events older than the cutoff only when all of their
deliveries are finished; deliveries, attempts and replays cascade.

## Durability

Events and deliveries are committed before the `202` response is sent, so
an accepted webhook survives a crash or restart. Pending and retrying
deliveries live in the same table and are picked up again by any instance.
