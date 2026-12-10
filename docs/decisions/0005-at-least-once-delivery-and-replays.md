# 0005: At-least-once delivery; replays create new deliveries

Status: accepted

## Context

Exactly-once delivery over HTTP is impossible without the receiver's
cooperation. A request can succeed at the destination while its response is
lost, or the worker can crash before recording the result. Operators also
need to replay failures without losing the record of what happened.

## Decision

HookRelay guarantees **at-least-once** delivery. Every request carries
stable `X-HookRelay-Event-Id` and `X-HookRelay-Delivery-Id` headers, plus
`X-HookRelay-Attempt`. Consumers must deduplicate on the event ID (or on
their own business key) and make handlers idempotent.

A **replay** never mutates history. It inserts a `replays` row (who, why,
when) and a new delivery that links to it (`replay_id`) and to the original
delivery (`replay_of`). Replayed requests carry `X-HookRelay-Replay: true`
and the original event ID. Bulk replay skips deliveries that are not failed,
and its filter mode skips deliveries that were already replayed, so
repeating a bulk replay does not fan out duplicates.

Retry classification: network errors, timeouts, 408, 425, 429 and 5xx are
retried with exponential backoff and equal jitter, capped per destination and
honouring `Retry-After`. Any other response, including 3xx, fails
immediately, because retrying won't change it. The operator can replay once
the receiver is fixed.

## Rejected alternatives

- **Resetting the original delivery to pending on replay:** this loses the
  attempt history and the audit trail.
- **Retrying every 4xx:** this wastes attempts on permanent errors and delays
  the signal that something needs fixing.
