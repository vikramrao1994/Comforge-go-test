# 0003: SSRF protection is enforced at dial time

Status: accepted

## Context

Destinations are arbitrary URLs entered by users. Without protection,
HookRelay could be used to reach cloud metadata endpoints, databases or admin
panels on its private network. Validating the URL when it is saved is not
enough: DNS can change after validation (DNS rebinding), and a public
endpoint can redirect to an internal one.

## Decision

The outbound client's `net.Dialer.Control` hook checks the resolved IP
address of every connection against the policy. Loopback, RFC 1918,
link-local (including `169.254.169.254`), CGNAT, unspecified, multicast,
documentation and benchmark ranges, unique-local and NAT64/6to4 prefixes
are all blocked. IPv4-mapped IPv6 addresses are unmapped first. Redirects
are never followed (a 3xx response is recorded as a non-retryable failure),
and environment proxies are ignored. Saving a destination also resolves its
host and rejects private addresses, which gives users early feedback.

Exceptions must be explicit (`HOOKRELAY_SSRF_ALLOW_CIDRS`). They are logged
as a warning at startup and shown on the Settings page. The defaults are the
same in development and production; the Compose file sets an exception only
for its own network.

## Rejected alternatives

- **Validating only when the destination is saved:** defeated by DNS
  rebinding.
- **Following redirects with re-validation:** adds complexity for little
  value. Webhook endpoints should not redirect, and failing loudly tells the
  user to fix the URL.
- **An egress proxy:** a valid deployment option, but it shouldn't be
  required for a safe default.
