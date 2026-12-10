# 0001: PostgreSQL is the delivery queue

Status: accepted

## Context

HookRelay must deliver webhooks durably, survive restarts, let several workers
run safely, and make event persistence and delivery scheduling atomic. The
issue rules out requiring an external message broker for the first release, and
PostgreSQL is already the only required external service.

## Decision

The `deliveries` table is the work queue. Ingestion inserts the event and one
`pending` delivery per enabled destination in a single transaction, then
`pg_notify` wakes workers (the notification is only sent on commit). Workers
claim due rows with `SELECT … FOR UPDATE SKIP LOCKED`, set `status =
'processing'` with a lease (`locked_by`, `locked_until`), make the HTTP request
outside any transaction, and record the attempt plus the next state in one
transaction guarded by `locked_by` and `attempt_count`. A reaper returns
deliveries with expired leases to the queue and records the interrupted
attempt. Polling (default 1s) is the fallback when a notification is missed.

Delivery is at-least-once: a crash after the destination responds but before
the result is committed causes a repeat. Every request carries stable
`X-HookRelay-Event-Id` and `X-HookRelay-Delivery-Id` headers for consumer
deduplication.

## Rejected alternatives

- **Redis / NATS / RabbitMQ**: a second stateful service to run and back up,
  and no atomic write with the event row without an outbox anyway.
- **In-memory channels**: lose accepted work on restart.
- **Holding a row lock for the whole HTTP request**: ties a database connection
  to every in-flight request and to the slowest destination.
