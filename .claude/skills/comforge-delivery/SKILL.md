---
name: comforge-delivery
description: Use when delivering, recovering or cleaning up a governed Comforge ticket: publishing its pull request and completion record. Not for ordinary commits.
---

# Delivering a governed ticket

1. `comforge context --initiative <TICKET> --agent`: clear every blocker first (uncommitted changes, missing trailer, unvalidated head).
2. `comforge verify <TICKET> --agent` on the exact head.
3. `comforge deliver <TICKET> --title "<title>" --result result.json --agent` without `--execute` is the plan: read it. Execute only with the owner's authorization for this ticket.
4. Evidence for review: `comforge artifacts attach --pr N <screenshots, reports, data> --purpose evidence --commit HEAD` (plan, then `--execute` where `artifacts:write` is granted). Bind it to the head you deliver and never commit transient binaries to Git.
5. An interrupted delivery: `comforge recover <TICKET>`, plan first. After the merge: `comforge cleanup <PR>`.

Work that began outside the lifecycle: `comforge spec adopt <TICKET> --issue N` for a hand-written issue, `comforge adopt <TICKET> --issue N --pr P --expect-head SHA` for an existing pull request (plan first; the earlier commits stay ungoverned), or carry the commits over with `git cherry-pick -x`. `comforge doctor` reports what blocks the lifecycle.

Never: merge, approve, deploy, or treat a plan or a recommendation as an authorization. Never relax `specification.required`, a capability or the authorization mode to get unblocked: report the blocker to the owner.
