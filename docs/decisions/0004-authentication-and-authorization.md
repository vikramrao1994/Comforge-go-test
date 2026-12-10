# 0004: Sessions for people, scoped tokens for automation, two roles

Status: accepted

## Context

Administrative access needs secure authentication, CSRF protection and
enough authorization to give teammates read-only access. Ingestion must
authenticate per source, independently of admin credentials. Enterprise
SSO and multi-tenancy are out of scope.

## Decision

- **Passwords** use Argon2id (RFC 9106: 64 MiB, t=3, p=2) in PHC format.
  Unknown emails still pay the verification cost, so timing doesn't reveal
  which accounts exist. Login is rate-limited per client IP.
- **Sessions** use a 256-bit random token in an `HttpOnly`, `SameSite=Lax`
  cookie, which is `Secure` when `BASE_URL` is HTTPS. Only its SHA-256 is
  stored. Sessions have absolute and idle expiry, and changing a password
  revokes the user's other sessions.
- **CSRF:** each session has a synchronizer token, sent as a form field or the
  `X-CSRF-Token` header (htmx sends it on every request). Unsafe requests
  also require a same-origin `Origin` or `Referer` header.
- **API tokens** (`hr_…`) are stored hashed and carry a scope of `viewer`
  or `admin`. The effective role is the lower of the scope and the owner's
  current role. Tokens cannot mint other tokens.
- **Roles:** `admin` (read/write) and `viewer` (read-only). Checks are
  enforced in the service layer, so the API and the dashboard cannot
  diverge. The last admin cannot be demoted or deleted.
- **Ingestion** authenticates only with the source's signing secret. Admin
  credentials are ignored at `/in/…`.

## Rejected alternatives

- **JWTs:** sessions need server-side revocation anyway, and opaque tokens
  are simpler to rotate and audit.
- **bcrypt:** fine, but Argon2id is the current recommendation and is
  memory-hard.
