# Dashboard design

This is the interface specification the dashboard is built from. It defines
the visual system, the shared components, and the layout of each screen.

## Principles

- **An operations tool first.** The questions people bring are "is anything
  failing?", "what did this webhook contain?" and "did it get there?". Every
  screen answers one of these questions above the fold.
- **Status is never colour alone.** Each status badge combines a coloured dot,
  a text label and, in tables, an icon-free text column. That keeps it
  readable for colour-blind users and in monochrome screenshots.
- **Server-rendered, progressively enhanced.** Every page works as plain HTML
  forms and links. htmx makes filters, pagination, toggles and replays swap in
  place without a full reload. Without JavaScript, the same requests navigate
  normally.
- **Secrets are shown once.** A secret appears only in the response to its
  creation or rotation, inside a "copy it now" callout. After that, screens
  show at most a 4-character hint.

## Visual system

| Token | Light | Dark | Use |
|---|---|---|---|
| `--bg` | `#f7f8fa` | `#0d1117` | page background |
| `--surface` | `#ffffff` | `#161b22` | cards, tables |
| `--border` | `#e3e6eb` | `#2a313c` | dividers |
| `--text` | `#14181f` | `#e6edf3` | body |
| `--muted` | `#5b6573` | `#8b96a5` | secondary text |
| `--accent` | `#4f46e5` | `#8b8cf8` | primary actions, focus |
| `--ok` | `#15803d` | `#3fb950` | succeeded |
| `--warn` | `#b45309` | `#d29922` | retrying |
| `--err` | `#b91c1c` | `#f85149` | failed |
| `--info` | `#1d4ed8` | `#58a6ff` | pending / processing |

Every text and background pair meets WCAG AA contrast (4.5:1).

- **Type:** the system UI font stack (no web fonts, which keeps the CSP
  strict). Sizes are 12/13/14/16/20/24 px, and body text is 14 px. IDs, URLs and
  payloads use `ui-monospace`.
- **Spacing:** a 4 px base scale (4, 8, 12, 16, 24, 32). Cards use 16 to 24 px
  padding.
- **Radius:** 8 px on cards and 6 px on controls. **Elevation:** a 1 px border
  plus a subtle shadow on dialogs only.
- **Theme:** follows `prefers-color-scheme` by default. The sidebar toggle
  cycles system, light and dark, and the choice is stored in `localStorage`. A
  pre-paint script applies it, so the page doesn't flash the wrong theme.

## Layout

```
┌────────────┬──────────────────────────────────────────────────────┐
│ ◆ HookRelay│  Page title                         [Primary action] │
│            │  One-line description                                 │
│ Overview   ├──────────────────────────────────────────────────────┤
│ Sources    │  [filters …………………………………………………………………]                    │
│ Destinations│ ┌──────────────────────────────────────────────────┐ │
│ Events     │  │ table / cards                                     │ │
│ Deliveries │  └──────────────────────────────────────────────────┘ │
│ Settings   │  ‹ Previous   Showing 1–50   Next ›                    │
│            │                                                        │
│ ◐ Theme    │                                                        │
│ user@… ⎋   │                                                        │
└────────────┴──────────────────────────────────────────────────────┘
```

- **Desktop (≥ 900 px):** a fixed 232 px sidebar, with content up to 1200 px
  wide.
- **Mobile:** the sidebar becomes a top bar with a `<details>` menu, so it
  needs no JavaScript. Tables scroll horizontally inside their card, the key
  columns come first, and filter bars wrap.
- **Skip link:** "Skip to content" is the first focusable element. Every page
  has one `<h1>`, and landmarks are `nav` and `main`.

## Components

| Component | Behaviour |
|---|---|
| Stat card | Label, large value and a sub-line (for example "of 1,204 completed"). |
| Status badge | `● Succeeded` and similar. The colour comes from the status token; the text is always present. |
| Filter bar | A GET form. htmx submits it on `change` and on keyup (debounced 300 ms), swaps the results region and pushes the URL, so filtered views are shareable. |
| Table | Sticky header, row links on the primary cell, and right-aligned numbers. |
| Pagination | Previous/Next links with a "Showing x–y" label. It avoids expensive `count(*)` on large tables. |
| Empty state | An explanation plus the next step (for example "Create a source" or "Send a test webhook"). |
| Flash / toast | An `aria-live="polite"` region for success messages, and `role="alert"` for errors. |
| Confirm dialog | A native `<dialog>` opened for any element with `hx-confirm`. It names the object being deleted and its consequences. The confirm button is focused, and Esc cancels. |
| Code block | Monospace, with a copy button that announces "Copied" to screen readers. |
| Loading | `hx-indicator` spinners on filter regions and buttons, and the `aria-busy` attribute on the swapping region. |
| Error state | Inline field errors (`aria-describedby`) on forms. Server errors show the request ID so operators can search the logs. |

## Screens

### Overview
Window switcher (24h, 7d, 30d) → five stat cards (Events received, Success
rate, Failed deliveries, Queued deliveries, Avg. attempt duration) → an
activity chart of stacked bars (events beside succeeded and failed
deliveries), rendered server-side as SVG with a data table fallback → a
two-column row: **Recent failures** (each row links to its delivery, with a
Replay button) and **Recent webhooks**.

### Sources
- **List:** name, status toggle, ingestion URL (copy), events in the last 24h,
  last event time and destination count.
- **Detail:** the ingestion URL; integration examples (curl, Node.js, Python,
  Go) in a `<details>` group; signing settings with Rotate secret (with an
  option to keep the previous secret valid for 24h); linked destinations; and
  recent events.
- **Form:** name, description, signature mode (with an explanation of each),
  header names and destination checkboxes.

### Destinations
- **List:** name, URL, enabled state, 7-day success rate, failed and queued
  counts, and p95 latency.
- **Detail:** 7-day statistics cards, "Send test request" (the result is
  swapped inline), settings, outbound signing secret (hint plus Rotate),
  linked sources and recent deliveries.
- **Form:** URL, timeout, retry policy (max attempts, initial and maximum
  backoff, with a preview of the resulting schedule), max in-flight, custom
  headers (name plus a value that stays blank to keep the stored one) and
  source checkboxes.

### Events
- **List:** filters for source, destination, delivery status, date range and
  search (event ID, idempotency key or payload text). Columns are time,
  source, event ID, size, deliveries and failures.
- **Detail:** metadata; headers with credentials redacted; the payload
  (pretty-printed when it is JSON); deliveries for this event; and "Replay to
  destination…" (a select plus a reason) with the replay history.

### Deliveries
- **List:** status tabs (All, Pending, Retrying, Failed, Succeeded), plus
  filters for source, destination, date range and search. Checkboxes on failed
  rows feed **Replay selected**, and **Replay all failed matching filters**
  sits behind a confirmation.
- **Detail:** a status header (attempt *n*/*max* and next retry time); a
  timeline of attempts (status code, duration, sanitized error, response
  snippet); replay provenance ("Replay of dlv_… requested by … : reason");
  replays of this delivery; and a Replay button.

### Settings
Profile and password change; API tokens (create with read or read-write
scope, where the token is shown once, and revoke); users for admins (invite,
change role, remove); and system information (version, retention, worker
count, signature tolerance, SSRF exceptions, and so on).

### Login
A centred card with email, password and "Sign in". The error message is
generic ("Invalid email or password"), and rate-limited attempts show when to
retry.
