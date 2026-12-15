# AI2Jarvis Distribution

This branch adapts Kedaya v2.5.9 for AI2Jarvis. Upstream copyright notices and the
LGPL license are retained. The original source snapshot is preserved on
`kedaya-v2.4.3`.

## 2.5.9 Integration

See the [stable merge report](merges/kedaya-v2.5.9.md) for the blue/green
deployment checks, native IPv6 and subsite proxy compatibility, retained fixes
and the 11 migrations required when upgrading from 2.5.3.

## 2.4.50 Integration

See [the integration report](merges/kedaya-v2.4.50.md) for the stable-line merge,
retained customizations, verification and migrations 431-447. The distribution
version is `2.4.50`. Upstream's eligible zero-output user-charge waiver is retained,
while upstream account costs remain visible. This source merge does not publish
a release, deploy production, or include the abandoned SmartWS/operations beta.

## 2.4.40 Integration

See [the integration report](merges/kedaya-v2.4.40.md) for the stable-line merge,
preserved distribution behavior and migration requirements. The distribution
version is `2.4.41`; our existing `v2.4.40` belongs to an earlier custom release.
The source merge does not create a release tag or change production traffic.

## 2.4.23 Integration

See [the integration report](merges/kedaya-v2.4.23.md) for upstream changes,
retained distribution features, validation and deployment requirements.
The source merge does not publish a release or switch production traffic.

## 2.4.9 Integration

The release tag `v2.4.9` resolves to
`6cbdcf6677aec5410df3b4505c4fa619a0649a65`. The distribution version is
`2.4.9-ai2jarvis.1`. Retain full access for administrator roles, legacy payment
envelopes and payment-history sources, site branding, same-origin documentation,
the Infinite Canvas menu toggle, and the serving-canary request-audit override.

Migrations 352-355 replace the usage delete trigger with a statement-level
trigger, concurrently drop redundant traffic indexes and add settlement/rollup
indexes. Rehearse and apply these separately before starting a candidate in
`validate` mode. Keep concurrency-slot cleanup disabled, preserve existing
HTTP/2 windows and performance settings, and transfer maintenance/financial
workers only after draining the previous serving instance. Do not roll back
business data or payments when reverting an application build.

## 2.4.4 Integration

The upstream release tag is `v2.4.4`, pointing to commit
`a214cf1f82d7ca221d726d5cf44ad825ea818156`. The distribution version is
`2.4.4-ai2jarvis.1`; source builds must not inherit the older upstream VERSION
file value.

The merge includes upstream disconnect billing fixes, response ID search,
personal management API keys, backup encryption and rate limits, and channel
monitor latency corrections. Existing branding, the opt-in Infinite Canvas menu,
same-origin tutorial navigation, omitted platform-quota preservation, and the
optional legacy payment-envelope compatibility remain in place.

Before deploying, back up and validate migrations 346 through 349. They add group
and usage-log fields, concurrent usage-log indexes, and the personal API-key table.
Keep production migration mode at `validate`; applying migrations and directing
traffic to this build are separate deployment steps, not part of the source merge.

Validation includes 343 frontend assertions, frontend type checking and production
build, backend build and vet, and focused backend unit tests for the new features
and retained compatibility. One upstream socket-timing test remains unresolved:
`TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_ClientDisconnectClosesUpstreamAndEstimates`.
It also fails intermittently on an untouched `v2.4.4` checkout on macOS, sometimes
consuming the terminal event before observing the closed client. It was excluded
from the otherwise passing focused backend run; no WebSocket runtime changes or
weakened test assertions were introduced in this merge.

## Site Configuration

The administrator's public settings remain authoritative for the site name,
subtitle, logo, API base URL, documentation URL, and support contact. The initial
browser title is generic until site settings load; the main-site fallback name is
AI2Jarvis, while subsites use their own configured name or domain. Homepage and documentation examples
use the configured API base URL, including when the console and API use different
domains. Logo MIME types are not assumed to be SVG.

For an isolated acceptance environment, configure its own API base URL and a
visible environment suffix in the site name. Do not copy payment availability or
enable background work against a production snapshot.

## Deployment Status

The frontend adaptation does not by itself certify migration from official
Sub2API. The first transition must address credential-storage compatibility,
administrator API access for integrations, payment calculations, and rollback.
After migration, blue/green candidates must validate the shared schema, preserve
concurrency slots, and coordinate background workers before receiving traffic.

Do not replace the production main branch or use a mutable image tag as part of
this branding change.
