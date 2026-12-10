# Delivery lifecycle, retries and replay

## States

```mermaid
stateDiagram-v2
  [*] --> pending: event accepted
  pending --> processing: worker claims (lease)
  retrying --> processing: due again
  processing --> succeeded: 2xx
  processing --> retrying: retryable failure, attempts left
  processing --> failed: non-retryable, or attempts exhausted
  processing --> retrying: lease expired (worker died), attempts left
  processing --> failed: lease expired, attempts exhausted
  succeeded --> [*]
  failed --> [*]
```

| Status | Meaning |
|---|---|
| `pending` | Waiting for its first attempt |
| `processing` | Leased by a worker; a request is in flight |
| `retrying` | Attempted at least once; the next attempt is scheduled at `next_attempt_at` |
| `succeeded` | The destination answered 2xx |
| `failed` | Terminal: a non-retryable response, or attempts exhausted. Can be replayed |

A disabled destination receives no new deliveries. Deliveries it already has
stay queued until it is re-enabled. Disabling a source rejects its webhooks
with `403`.

## Each attempt

A worker sends `POST` to the destination URL with the original body and
`Content-Type`, plus:

| Header | Value |
|---|---|
| `X-HookRelay-Event-Id` | Stable per event; use it to deduplicate |
| `X-HookRelay-Delivery-Id` | Stable per (event, destination) delivery |
| `X-HookRelay-Attempt` | 1, 2, 3… |
| `X-HookRelay-Timestamp` | Unix seconds when sent |
| `X-HookRelay-Signature` | `t=<unix>,v1=<hex HMAC-SHA256 of "t.body">`, signed with the destination's secret |
| `X-HookRelay-Replay` | `true` for deliveries created by a replay |
| *custom headers* | As configured on the destination (decrypted at send time) |

Each attempt is bounded by the destination timeout (1–60 s). HookRelay reads
up to `HOOKRELAY_MAX_RESPONSE_BYTES` of the response and keeps up to 4 KB of
it, sanitized, for display. Redirects are never followed.

## Retry policy

| Result | Outcome |
|---|---|
| 2xx | `succeeded` |
| network error, timeout, 408, 425, 429, 5xx | retry if attempts remain, otherwise `failed` |
| any other status (3xx, 400, 401, 403, 404, 422, …) | `failed` immediately |

Delays use exponential backoff with *equal jitter*. Before attempt *n*,
`d = min(max_backoff, initial_backoff × 2^(n−2))` and HookRelay waits
uniformly between `d/2` and `d`. A longer `Retry-After` from the destination
wins, capped at `max_backoff`. The defaults are 8 attempts, a 10 s initial
backoff and a 1 h maximum: roughly 10 s, 20 s, 40 s, 80 s, 160 s, 320 s and
640 s, over about 20 minutes. The destination form previews the schedule.

## Concurrency and isolation

- `HOOKRELAY_WORKERS` (default 8) workers per process each claim one delivery
  at a time with `SKIP LOCKED`. Two workers, in one process or several, never
  process the same delivery at the same time.
- Each destination has `max_in_flight` (default 4). Deliveries for a
  destination at its limit are skipped while claiming. A slow or failing
  destination can therefore occupy at most that many workers, and other
  destinations keep flowing. Under contention the limit can briefly be
  exceeded by one or two requests.
- Failing destinations back off quickly, so their deliveries stop competing
  for workers.

## Crashes, restarts and shutdown

- An accepted event and its deliveries are committed before the `202`
  response, so they survive any crash.
- A claimed delivery has a lease of the destination timeout plus 30 s. If the
  process dies, the reaper requeues the delivery after the lease expires and
  records an *interrupted* attempt. The destination may or may not have
  received that request.
- On `SIGTERM`, readiness fails first. HTTP stops accepting requests and
  in-flight ones finish. Workers stop claiming and finish their current
  requests, within `HOOKRELAY_SHUTDOWN_TIMEOUT` (default 30 s). Requests still
  running at the deadline are cancelled; their attempt is recorded and the
  delivery is retried immediately after restart.

## At-least-once: what consumers must do

HookRelay may deliver the same event more than once, for example after a
timeout where the destination actually processed the request, after a crash
mid-request, or after a replay. Receivers should:

1. Verify `X-HookRelay-Signature` (see [webhooks.md](webhooks.md)).
2. Deduplicate on `X-HookRelay-Event-Id`, or on a business key in the payload,
   and make side effects idempotent.
3. Respond 2xx quickly (within the timeout) and process asynchronously if the
   work is slow.
4. Use 4xx only for permanent rejections. HookRelay won't retry them.

## Replay

| Action | Where | Notes |
|---|---|---|
| Replay one delivery | Delivery page, `POST /api/v1/deliveries/{id}/replay` | Only finished (`succeeded` or `failed`) deliveries |
| Replay an event to any destination | Event page, `POST /api/v1/events/{id}/replay` | The destination doesn't need to be linked to the source |
| Replay selected failed deliveries | Deliveries → Failed tab, `POST /api/v1/deliveries/replay` | Deliveries that aren't failed are skipped and reported |
| Replay all failed matching filters | Same page and endpoint (`filter`) | Up to 500 per request; skips deliveries already replayed |

A replay never changes existing records. It creates a `replays` row
(requester, reason, time) and a **new** delivery with its own attempt
history, linked to the original (`replay_of`). Replays are marked with
↻ Replay in the dashboard, `is_replay` in the API, and
`X-HookRelay-Replay: true` on the wire. Use the **Replays only** filter to
inspect their outcomes.
