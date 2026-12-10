# REST API

The full specification is OpenAPI 3.1. It lives at
[`internal/http/api/openapi.yaml`](../internal/http/api/openapi.yaml) and is
served by every instance at **`/api/openapi.yaml`**, so it can be loaded into
Swagger UI, Redoc, Postman or a client generator.

## Authentication

Create a token under **Settings → API tokens**. Choose *read-only* or
*read/write* and an expiry. Then send it:

```bash
export HR=http://localhost:8080 TOKEN=hr_…
curl -H "Authorization: Bearer $TOKEN" $HR/api/v1/me
```

Errors are `application/problem+json`:
`{"title":"Forbidden","status":403,"detail":"your role does not allow this action","request_id":"…"}`.
Validation errors (`422`) include `field`.

## Examples

```bash
# Register a destination (the response includes signing_secret, shown once)
curl -sX POST $HR/api/v1/destinations -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "name": "Orders service", "url": "https://orders.example.com/webhooks",
  "timeout_seconds": 10, "retry": {"max_attempts": 8, "initial_backoff_seconds": 10, "max_backoff_seconds": 3600},
  "headers": [{"name": "Authorization", "value": "Bearer downstream-token"}]
}'

# Create a source routed to it (the response includes ingest_url and signing_secret)
curl -sX POST $HR/api/v1/sources -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Shop", "signature_mode": "hookrelay", "destination_ids": [1]}'

# Search events: payload text, by source, a date range, paginated
curl -s "$HR/api/v1/events?q=ord_123&source=1&from=2026-12-01&limit=20" -H "Authorization: Bearer $TOKEN"

# Failed or retrying deliveries for one destination
curl -s "$HR/api/v1/deliveries?destination=1&status=failed,retrying" -H "Authorization: Bearer $TOKEN"

# A delivery with every attempt and its replay links
curl -s $HR/api/v1/deliveries/dlv_… -H "Authorization: Bearer $TOKEN"

# Replay one delivery, or all failed deliveries for a destination since yesterday
curl -sX POST $HR/api/v1/deliveries/dlv_…/replay -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"reason":"fixed in v2.3.1"}'
curl -sX POST $HR/api/v1/deliveries/replay -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"filter": {"destination_id": 1, "from": "2026-12-09T00:00:00Z"}, "reason": "outage recovery"}'

# Test connectivity
curl -sX POST $HR/api/v1/destinations/1/test -H "Authorization: Bearer $TOKEN"
```

## Endpoints

| Method and path | Purpose |
|---|---|
| `POST /in/{token}` | Ingest a webhook (source signature, not API auth) |
| `GET /api/v1/me` | Current principal |
| `GET, POST /api/v1/sources` · `GET, PUT, DELETE /api/v1/sources/{id}` · `POST …/rotate-secret` | Sources |
| `GET, POST /api/v1/destinations` · `GET, PUT, DELETE /api/v1/destinations/{id}` · `POST …/rotate-secret` · `POST …/test` | Destinations |
| `GET /api/v1/events` · `GET /api/v1/events/{id}` · `POST /api/v1/events/{id}/replay` | Events |
| `GET /api/v1/deliveries` · `GET /api/v1/deliveries/{id}` · `POST …/{id}/replay` · `POST /api/v1/deliveries/replay` | Deliveries and replay |
| `GET /api/v1/stats/overview?window=24h\|7d\|30d` | Dashboard statistics |
| `GET /healthz` · `GET /readyz` · `GET /metrics` · `GET /api/openapi.yaml` | Operations |
