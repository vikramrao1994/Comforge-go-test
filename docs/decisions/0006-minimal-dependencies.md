# 0006: Minimal dependencies

Status: accepted

## Context

HookRelay is security-sensitive infrastructure. Every dependency adds
supply-chain risk, upgrade work and attack surface.

## Decision

The application depends only on `jackc/pgx` (PostgreSQL driver and pool)
and `golang.org/x/crypto` (Argon2id). Everything else uses the standard
library or a small in-repo package:

- routing: `net/http.ServeMux` method and path patterns
- logging: `log/slog` with a redaction hook
- migrations: embedded SQL files, applied in transactions under an advisory
  lock
- metrics: a small Prometheus text exposition writer
- rate limiting: an in-memory token bucket
- encryption: AES-256-GCM
- IDs: time-sortable 128-bit IDs

The only frontend asset is htmx, which is vendored. Tooling (staticcheck,
govulncheck, Comforge) is pinned, and it isn't linked into the binary.

## Rejected alternatives

- **chi or echo, goose, prometheus/client_golang:** each is good, but the
  standard library or a small package covers HookRelay's needs, and the
  in-repo versions are fully tested.
