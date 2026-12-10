# Security

This page lists the threats HookRelay is designed against and how each is
mitigated. Report vulnerabilities privately through the repository's GitHub
security advisories, not public issues.

| Area | Mitigation |
|---|---|
| **Admin authentication** | Argon2id password hashes; a generic error for an unknown email or a wrong password, with equal verification time; per-IP login rate limit; minimum password length of 12 |
| **Sessions** | 256-bit random tokens in `HttpOnly`, `SameSite=Lax` cookies (`Secure` over HTTPS); only SHA-256 hashes stored; absolute and idle expiry; other sessions revoked when the password changes |
| **CSRF** | A synchronizer token per session (form field or `X-CSRF-Token`), plus a same-origin check on `Origin`/`Referer` for every state-changing request |
| **Authorization** | `admin` and `viewer` roles, checked in the service layer for both the API and the dashboard; API token scope can only lower the owner's role; tokens cannot create tokens |
| **Ingestion authentication** | A per-source secret, verified with `hmac.Equal` (constant time); a timestamp tolerance blocks replayed requests; rotation with an optional 24 h overlap; admin credentials are never accepted at `/in/…` |
| **Secrets at rest** | Source secrets, destination secrets and custom header values are encrypted with AES-256-GCM. The associated data binds each ciphertext to its purpose, and keys can be rotated (`HOOKRELAY_ENCRYPTION_KEYS=new,old`). Session and API tokens are stored as SHA-256 hashes |
| **Secret exposure** | Secrets appear once, in the create or rotate response. After that, the UI and API show only a 4-character hint and header *names*. Edit forms never echo values back |
| **SSRF** | Resolved-IP checks at dial time (defeats DNS rebinding); private, loopback, link-local, metadata and reserved ranges are blocked; redirects are not followed; proxies are ignored; exceptions only through `HOOKRELAY_SSRF_ALLOW_CIDRS`. See [ADR 0003](decisions/0003-ssrf-protection-at-dial-time.md) |
| **Resource limits** | Request body limit (ingestion is configurable; the API and dashboard are capped at 1 MiB); outbound response read limit; per-attempt timeouts; HTTP server read and write timeouts and a header size limit; rate limits per source, per API client IP and for login |
| **Injection** | All SQL is parameterized (`pgx` placeholders), and dynamic `LIKE` patterns are escaped; `html/template` escapes output contextually; header names and values are validated (no CR/LF) |
| **Browser hardening** | A strict CSP (`script-src 'self'`, no inline scripts, htmx `eval` disabled), `frame-ancestors 'none'`, `X-Content-Type-Options`, `Referrer-Policy`, `COOP`, and HSTS over HTTPS |
| **Logs and stored data** | `slog` replaces attributes with sensitive names; credentials in URLs and error strings are redacted before storage; inbound `Authorization`, `Cookie`, signature and API-key headers are stored as `[REDACTED]`; failures show a request ID instead of internals |
| **Open redirects** | The login `next` parameter accepts only local paths |
| **Supply chain** | Two Go dependencies; CI runs `govulncheck` and `npm audit`; GitHub Actions are pinned to commit SHAs |
| **Container** | Distroless static image, running as UID 65532 (`nonroot`), with no shell and a read-only-friendly filesystem |

## Production checklist

- Serve HookRelay behind TLS and set `HOOKRELAY_BASE_URL=https://…`. That
  enables `Secure` cookies and HSTS.
- If you run behind a reverse proxy, set `HOOKRELAY_TRUSTED_PROXIES` so
  client IPs (used for rate limits and logs) come from `X-Forwarded-For`
  correctly.
- Generate a unique encryption key and store it like a database password.
  Losing it makes stored secrets unreadable.
- Keep `HOOKRELAY_SSRF_ALLOW_CIDRS` empty unless destinations really live on
  a private network. When they do, list the narrowest ranges.
- Set `HOOKRELAY_METRICS_TOKEN`, or don't expose `/metrics` publicly.
- After the first sign-in, remove `HOOKRELAY_ADMIN_PASSWORD` from the
  environment and change the password.
- Give teammates the `viewer` role unless they need to make changes.
