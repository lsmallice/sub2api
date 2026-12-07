# Kedaya v2.4.40 Integration

Upstream tag `v2.4.40` resolves to
`09fef7d13f05e57c5870d8ced09b084b612c9698`, published December 7, 2026 at
23:13:34 Asia/Shanghai. The previous merged upstream baseline was `v2.4.34`
(`bc84f8bf68de34c9fdf4dd2aa29a0b31d49f4d74`). This adds 57 upstream commits.

The merge starts from the stable deployment-controller commit
`5e91cf838881581adee3fc7dc869f96606bc2fce`. No abandoned SmartWS/operations beta
branch is included. Distribution VERSION is `2.4.41`, since the distribution
already published its own, different `v2.4.40`. The upstream tag's stale VERSION
value is not used. This source integration creates no release tag and does not
deploy a new main or King binary.

## Integrated Changes

- Upstream timeout versus client-disconnect billing, partial-output metering,
  SSE parsing and multi-provider compatibility improvements.
- Request-body gzip pooling, HTTP transport reuse, leader lease heartbeat,
  throttled account last-use writes and cached public read endpoints.
- New traffic, API-key, account and subsite aggregation tables; separate gateway
  5xx reporting and exclusion of customer 4xx from availability calculations.
- Codex 0.174.0 GPT-6.2 metadata, upstream balance probe deduplication and host
  grouping, dashboard refresh fixes and updated navigation.
- Optional shared-address crypto payments, subsite balance controls, group
  synchronization, registration verification and payment hardening.

## Preserved And Reconciled Behavior

- Full administrator-role access, Ipv6 templates and fixed-source egress,
  same-site documentation, branding, historical payment labels and optional
  legacy payment encryption remain in the distribution.
- Keep the Infinite Canvas visibility switch in the new flat sidebar and keep
  live operations directly below the admin dashboard. Deployment management is
  retained in both normal and simple navigation.
- Mobile date selection keeps its modal with a separately visible Apply footer;
  desktop keeps its popover. Upstream immediate presets and relative-range
  refresh are integrated. Dashboard filters and refresh stay on one mobile row.
- Deposit risk acknowledgement continues to use shared key-rotation state,
  including errors from the new shared-address component; stale local denial
  state must not prevent resuming after acknowledgement.
- King deterministic parameter/image/context failures retain 400 semantics,
  stop identical retries and do not penalize account health. Explicit upstream
  gzip corruption and DeepSeek safety rejection are excluded from that generic
  classification so their dedicated upstream behavior remains authoritative.
- Buffered SSE tests distinguish typed invalid requests from untyped upstream
  failures while retaining observed usage and the existing billing policy.
- EasyPay checkout creation rejects non-success HTTP status before interpreting
  a JSON success envelope. Errors identify the HTTP status without exposing
  the proxy's HTML or payment credentials. Query/refund protocol fallbacks are
  unchanged.

## Validation

Toolchains: Go 1.26.11, Node 24.22.3 and pnpm 9.15.5. Dependencies were installed
from the frozen lockfile in this isolated checkout.

- Frontend: 681 files / 6,780 tests passed after reconciling navigation, locale
  fixtures and the distinction between a draft date edit and an immediate preset.
- Main and development-console TypeScript checks passed. Frontend lint has no
  errors; the upstream unused `PopoverStub` warning remains.
- Development console: 57 tests passed. Blue/green controller: 25 tests passed.
- Local browser verification covers desktop 1440x1000 and mobile 390x844,
  dashboard navigation and date picker visibility, without production API calls.
- PostgreSQL 18 isolated migration rehearsal passed on an empty database and
  on a database initialized by the current stable binary. The new binary and
  old stable binary both accept the upgraded migration checksums/schema.
- Race checks passed for the request-error contract (including 64 combinations
  of real King fixture wire output), upstream gzip and DeepSeek safety handling,
  native Ipv6, provider encryption and EasyPay/EPUSDT providers.
- Production frontend, Linux amd64 static embedded binary and embedded web
  tests passed. SPA file/layout and embedded-manifest verification passed.
- `go vet -p 2 ./...` and the sensitive-file/whitespace checks passed.
- Full backend `go test -tags=unit -p 2 ./...` passed after the integration fixes.

These checks do not simulate production-sized index build time, real chain
payments or a live Linux bound Ipv6 address. The full integration-tagged backend
suite and Linux-only socket tests were not run.

## Migration And Deployment Boundary

There are 21 new SQL migrations, numbered 410 through 430. Historical migration
files and the distribution's Ipv6 migration files are unchanged. Files 417, 424
and 425 build indexes concurrently outside transactions. Other new migrations
carry a five-second lock timeout.

Most changes add columns, tables or indexes. Migration 412 also replaces the
user auth invalidation trigger function to include balance-disabled transitions.
New pricing defaults and balance-disabled fields default off, shared-address
checkout is opt-in, subsite ranking defaults private and automatic group rules
default empty. Subsite self-operated monitoring defaults visible, and subsite
email verification now has its own default-off field; review these settings
before production adoption.

Old binaries do not understand the new balance freeze, pricing or shared-address
features. Do not enable them while old and new versions share traffic. Before
release, back up the live database, apply migrations separately, start the
inactive candidate in validation mode and use the existing blue/green rollout.
Preserve the Ipv6 runtime state, concurrency slots, physical-port capture slots,
HTTP/2 settings and all current entrypoints. Move background ownership only
after old requests drain. Roll back the binary/traffic, not financial data.

## Independent USDT Ingress Repair

The existing EasyPay `USDT (BEP20)` channel was failing before reaching its
payment provider: the private relay's source ACL did not include the address
observed after local NAT from host-network blue/green instances. That one source
was added to the existing private listener with a graceful proxy reload and
automatic rollback checks; no containers restarted or payment settings changed.

Authenticated GET and POST lookup of a historical paid order, invalid-merchant
rejection, source/method/path restrictions and both main instance health
endpoints were verified. Epay's enabled BEP20
channel and its HTTPS connection to BEpusdt were also verified. No payment was
created, transferred, credited, refunded or replayed. A real payment remains a
separate end-to-end acceptance step. This external repair is documented in the
owning deployment repository's `bluegreen/main/EPAY-REPAIR-20261208.md`.
