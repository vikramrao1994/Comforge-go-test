# 0002: Server-rendered dashboard with Go templates and htmx

Status: accepted

## Context

The dashboard needs filtering, pagination, in-place toggles, replays and
confirmations. It must also be accessible, responsive, and quick to load for
an operator during an incident. The issue asks for Go templates, htmx and
minimal client-side JavaScript.

## Decision

Every page is a complete HTML document rendered by `html/template`, and every
form and link works without JavaScript. htmx adds progressive behaviour:
filter forms and pagination request only the `results` block (`HX-Target:
results`) and push the URL so filtered views stay shareable; toggles,
deletes and destination tests post in place. htmx 2 is vendored and
embedded in the binary. The CSP allows scripts from `'self'` only, and htmx
`eval` is disabled. About 100 lines of `app.js` handle the theme, copy
buttons, native `<dialog>` confirmations and toasts. Charts are SVG
rendered on the server, each with a data-table fallback.

## Rejected alternatives

- **A single-page app (React/Vue):** a separate build toolchain, a JSON API for
  every view, and more client code to secure and keep accessible.
- **Inline scripts or a CDN for htmx:** these would weaken the CSP and add a
  runtime dependency on a third party.
