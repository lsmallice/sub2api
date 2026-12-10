# Kedaya v2.4.50 Integration

The stable distribution starts at `12c5905f93c5edf3856bf18d723bbaf9c3dee44f`
(distribution v2.4.41, upstream baseline Kedaya v2.4.40). It first merges the
v2.4.49 tag, then the newly published v2.4.50 tag at
`fd5da4bc54b232c8d8ac349b5f21528a4182f58d`. The final upstream baseline adds
48 commits. No abandoned SmartWS/operations beta branch is included.

The distribution VERSION is `2.4.50`; upstream tags are namespaced locally as
`kedaya-v2.4.49` and `kedaya-v2.4.50`. The tag's lagging VERSION file is corrected
without creating a distribution release tag. This task changes source code
only: no production database, routing, background owner, main or King binary
was changed, and no historical billing adjustment was executed.

## Integrated Changes

- Security hardening for Responses WS input, administrator step-up routes,
  backup SQL validation, payment transports and redirects, authentication and
  subsite isolation.
- Correct non-client context cancellation attribution; reduce inflated
  incomplete-input estimates; require confirmed upstream flex tier before
  applying the flex discount.
- Zero-output usage classification, bounded diagnostic retention, and the
  upstream zero-output user-charge waiver described below.
- Account/group hourly aggregation, 30-day account statistics, crypto address
  pool replenishment, and stale-pending sweep reservation fixes.
- Tenant-specific model restrictions, subsite withdrawals, funding breakdown,
  rates, and scoped redeem-code lookup.
- Feishu/WeCom user notifications, Kimi cache TTL compatibility, DeepSeek
  tool-output image and reasoning replay compatibility, and API documentation.
- v2.4.50 / PR #1014: nine SSE reader panic guards, active-model fallback pricing,
  upstream-model-aware cooldowns, custom BaseURL reasoning preservation,
  mid-conversation system/developer position preservation, and Gemini partial
  usage retention on read errors.

## Preserved Distribution Behavior

- All administrator roles retain full administration with their own actor
  identity; existing scoped-machine-key and step-up protections remain.
- Native Ipv6 allocation, account templates and bound-source transports remain.
  Independent DeepSeek group search providers use their own direct, validated
  destination; account-owned search still uses the bound account proxy/Ipv6.
- Existing EasyPay non-success HTTP rejection is now supplied by upstream's
  create-payment implementation. The redundant old helper is removed, and the
  distribution's HTML/error-success-envelope regression test still passes.
- Historical Alipay, chain-payment and redeem-code labels, optional legacy
  encrypted payment configuration, same-site documentation and AI2Jarvis
  branding remain.
- The independent Infinite Canvas menu switch is combined with upstream's
  AI-tools master switch. Both must permit the Canvas navigation entry.
- Cache percentages remain unlabeled in table cells, with green >=85%, amber
  >=65%, otherwise red, and zero/unavailable values hidden. Existing mobile
  layout, date-picker, exclusive-group reload and message-ID defaults remain.
- Blue/green deployment controls, real-time operations below the dashboard,
  physical capture slots, own-GitHub updater and background-job boundaries
  remain. The traffic bar animates width only, matching the new frontend guard.
- Existing deterministic request-error handling and protocol compatibility
  remain covered by unit and targeted race tests.

## Zero-Output Billing Policy

Upstream PR #1012 is retained without adding a separate policy switch. Eligible
token-billed requests with zero output, including confirmed client disconnects
before output and normally completed empty upstream responses, waive user-side
charges. Usage records, real observed input/cache tokens, diagnostic evidence,
upstream account statistics cost and account quota consumption remain.

Partial output, policy refusals, CyberBlocked, non-client truncated streams,
forced charges, media/tool/search/cache-storage and inherently zero-text-output
endpoints keep their separate existing rules. An upstream that charges an
eligible waived request still creates an operator cost. This integration does
not retrospectively refund or recalculate historical records.

During a mixed-version blue/green rollout, old and new processes can apply
different zero-output billing semantics. Schema compatibility alone does not
make that policy uniform; include this in rollout observation and user-facing
release notes. Ztest's external local responder and background forwarding are
not modified by the source merge.

## Validation

Toolchains: Go 1.26.11, Node 24.22.3, pnpm 9.15.5 with frozen lockfile.

- Full backend `go test -tags=unit -p 2 ./...` passed.
- Frontend: 699 files / 6,919 tests passed. Main and dev-console TypeScript
  checks passed. Lint has no errors; upstream's unused `PopoverStub` warning
  remains.
- Dev-console: 57 tests passed. Blue/green controller: 25 tests passed.
- Targeted race tests passed for zero-output billing, SSE panic recovery,
  reasoning replay, deterministic request errors, payment providers and Ipv6.
- `go vet -p 2 ./...`, native backend builds and production frontend build passed.
- The static Linux amd64 embedded build and embedded-web tests passed. The
  frontend manifest verifies the exact clean source commit and version 2.4.50;
  all 568 asset entries and the SPA bundle contract validate.
- Local Playwright checks at 1440x1000 and 390x844 cover dashboard, usage,
  deployments and documentation search. No page errors, outbound requests or
  document-level horizontal overflow were observed. The preview uses mock data.
- PostgreSQL 18 isolated rehearsal applied the old stable migration set and
  then migrations 431-447. Both old and new binaries accept the upgraded schema;
  targeted migration/partition/diagnostic integration tests pass and all
  indexes are valid.
- Previous SQL migrations, including native Ipv6 migrations, are unchanged.

The schema rehearsal uses a local test database, not a full-volume production
restore or index-duration benchmark. The complete integration-tagged backend
suite, real chain payments and live Linux bound-Ipv6 connections were not run.

## Release Requirements

There are 17 new SQL migrations, 431-447. Migration 433 creates a concurrent
account/time usage index and has partition-aware handling; migration 440
allows request type 7 without validating the whole table; 443 updates the
account scheduler trigger and 444 installs restricted partition helpers.
The remaining changes add aggregation, diagnostic, notification and subsite
structures. v2.4.50 adds no migration beyond v2.4.49.

Before production release, take a fresh backup, rehearse against the current
production schema/data, apply migrations separately, and start the inactive
candidate in validation mode. Preserve source-address state, concurrency slots,
capture slots, HTTP/2 tuning, current entrypoints and payment relays. Use the
existing blue/green controller for gradual traffic and natural drain; transfer
the single background-owner role only after old work is complete. Roll back
traffic/binaries, never financial data. RPC rate limits require separate
operational treatment and are not solved by this merge.
