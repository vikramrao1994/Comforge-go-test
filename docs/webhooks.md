# Webhook integration

## Sending webhooks to HookRelay

Create a **source**. You get an ingestion URL, `https://hooks.example.com/in/<token>`,
and a signing secret (`whsec_…`) that is shown once. Send `POST` (or
`PUT`) with any body up to `HOOKRELAY_MAX_BODY_BYTES` (1 MiB by default).

### Signature modes

| Mode | Header (configurable) | Value |
|---|---|---|
| `hookrelay` (default) | `X-HookRelay-Signature` | `t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`. Requests outside ±5 min are rejected (replay protection). Several `v1=` values are allowed. |
| `hmac_sha256` | e.g. `X-Hub-Signature-256` | `sha256=<hex HMAC-SHA256(secret, body)>` or plain hex (GitHub-compatible). No replay protection. |
| `none` | n/a | No verification. Use only on trusted networks. |

The HMAC key is the full secret string, including the `whsec_` prefix.

```bash
BODY='{"type":"order.created","data":{"id":"ord_123"}}'
TS=$(date +%s)
SIG=$(printf '%s.%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac "$HOOKRELAY_SECRET" | sed 's/^.* //')
curl -X POST "$INGEST_URL" -H 'Content-Type: application/json' \
  -H "X-HookRelay-Signature: t=$TS,v1=$SIG" -H 'Idempotency-Key: order-created-ord_123' \
  --data "$BODY"
```

Each source page in the dashboard shows ready-to-use snippets for curl,
Node.js, Python and Go. `cmd/sample-producer` is a complete Go example.

### Idempotency

Send `Idempotency-Key` (or the header the source names, for example
`X-GitHub-Delivery`). The first request with a key creates the event. A
repeat for the same source returns `200` with the original `event_id` and
`"duplicate": true`, and schedules nothing. This holds even for concurrent
retries, because a unique index enforces it. Keys are scoped per source and
can be up to 255 bytes.

### Responses

| Status | Meaning | Sender should |
|---|---|---|
| `202` | Stored; deliveries scheduled | — |
| `200` | Duplicate idempotency key | — |
| `400` | Invalid idempotency key | Fix the request |
| `401` | Missing or invalid signature | Check the secret and the signing code |
| `403` | Source disabled | Re-enable the source |
| `404` | Unknown ingestion token | Check the URL |
| `413` | Body too large | — |
| `429` | Rate limited (`Retry-After` is set) | Retry later |
| `503` | Temporarily unable to persist | Retry with backoff |

Bodies are JSON (`{"event_id", "duplicate", "deliveries"}` or `{"error",
"request_id"}`), and the event ID is also in the `X-HookRelay-Event-Id`
response header.

**Rotating a source secret:** in the dashboard or through the API, choose
whether to keep the previous secret valid for 24 hours. During that window
both secrets verify, so you can update senders without dropping events.

## Receiving webhooks from HookRelay

Verify the signature with the destination's secret (shown once when the
destination is created or rotated), check the timestamp, and deduplicate on
the event ID.

**Go**

```go
func verify(r *http.Request, body []byte, secret string) bool {
	var ts, sig string
	for _, part := range strings.Split(r.Header.Get("X-HookRelay-Signature"), ",") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || math.Abs(time.Since(time.Unix(unix, 0)).Seconds()) > 300 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(sig))
}
```

**Node.js**

```js
import { createHmac, timingSafeEqual } from "node:crypto";

export function verify(header, rawBody, secret) {
  const parts = Object.fromEntries(header.split(",").map((p) => p.split("=")));
  if (Math.abs(Date.now() / 1000 - Number(parts.t)) > 300) return false;
  const want = createHmac("sha256", secret).update(`${parts.t}.${rawBody}`).digest("hex");
  return want.length === parts.v1?.length && timingSafeEqual(Buffer.from(want), Buffer.from(parts.v1));
}
```

**Python**

```python
import hmac, hashlib, time

def verify(header: str, raw_body: bytes, secret: str) -> bool:
    parts = dict(p.split("=", 1) for p in header.split(","))
    if abs(time.time() - int(parts["t"])) > 300:
        return False
    want = hmac.new(secret.encode(), parts["t"].encode() + b"." + raw_body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, parts.get("v1", ""))
```

Always verify against the **raw** request body, before any JSON parsing.
`cmd/sample-receiver` is a complete receiver that verifies signatures and
deduplicates. See [delivery.md](delivery.md) for retry semantics and what
at-least-once delivery means for your handler.
