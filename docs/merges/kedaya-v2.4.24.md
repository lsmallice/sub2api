# Kedaya v2.4.24 Integration

Upstream release: `v2.4.24`, commit
`9103943bfe6f09c215c99c29b50c60c8bba97d5a`, published on 2026-12-03
at 00:34:08 Asia/Shanghai. The previous upstream baseline was `v2.4.23`,
commit `6a6e5b47cac88509ceb12b0faaa96820f713d61c`.

This merge incorporates six upstream commits, including PRs #828 through #832.
The distribution VERSION is `2.4.24`, correcting the upstream tag's stale
`2.4.23` VERSION file. This is a source merge only; it does not create a release
tag, push the branch, or deploy either application.

## Changes

- Anthropic API-key passthrough preserves request bodies, beta headers and
  eligible upstream errors, including when failover is exhausted. Financial
  and authentication error shielding and group redaction still apply.
- HTTP and WS outbound validation rejects unsafe destinations, disables
  automatic redirects, isolates public-only connection pools, bounds zstd
  decoding and validates Bedrock regions.
- Team dissolution, API-key authorization, disabled-key handling and WS
  admission use consistent authorization and balance checks. Wallet mutations
  acquire short-lived Redis fences against concurrent inflight reservations.
- Subsite bonus revocation, overdraft commission caps, refund commission
  idempotency and avatar decoding receive security fixes. Alipay partial
  refunds use their installment request identifiers rather than the shared
  original payment trade number.
- The frontend dependency override resolves `cross-spawn` to `7.1.2`.

## Integration Fixes

- Keep bound account proxy selection together with the new outbound guards
  across account tests, Gemini, Grok, SystemOne and the main gateway paths.
- Native Ipv6 transports retain the selected source for both HTTP and HTTPS,
  including TLS fingerprint connections and WS handshakes. An unavailable
  source fails locally instead of silently falling back to ordinary egress.
- Apply the shared public-address classifier to native Ipv6 destinations.
  Private, loopback, link-local, documentation and other reserved targets are
  rejected before dialing; resolved destinations remain pinned to literals.
- Keep exact, configured literal private-origin exceptions for main-site
  OpenAI account quality tests. Exceptions cannot be inherited by subsites,
  other platforms, different ports or an existing public-only request context.
  They always disable redirects and do not override the transport's global
  `AllowPrivateHosts=false` setting.
- Preserve native Ipv6 and SOCKS transport setup in the new WS dialer while
  retaining the upstream timeout, redirect and destination protections.
- Anchor the repeated-midnight calendar test to Havana's historical 2020
  fallback. The local timezone database no longer has a November 2026 fallback,
  so the previous future-rule assumption failed. Keep the 25-hour assertion and
  explicitly check the end boundary; production calendar logic is unchanged.

Existing distribution behavior remains: full administrator-role access when
configured, native Ipv6 allocation and account templates, own GitHub update
source, blue/green controls, historical payment labels and encryption
compatibility, current-site documentation, branding and mobile UI adjustments.

## Validation

Validation uses Go 1.26.11 and Node 24.22.3, with a frozen frontend lockfile
installed in an isolated copy. The existing shared `frontend/node_modules`
symlink is left unchanged.

- Focused native Ipv6, HTTP/WS transport, private-origin and Alipay refund tests
  passed.
- Main and development-console TypeScript checks and frontend lint passed.
- Full frontend suite: 644 files, 6,412 tests. There were 6,411 passes and one
  10-second SettingsView timeout during the parallel run. The same test passed
  alone in 858 ms with its original assertions and timeout; no test logic was
  changed. Development-console tests: 52 passed.
- `go test -tags=unit -p 2 ./...` completed: 96 packages passed; the service
  package had only the outdated Havana calendar assertion described above.
  After correcting the fixture, all `TestTrafficCalendar` cases passed on a
  focused rerun. The full Go suite was not repeated after this test-only edit.
- `go vet -p 2 ./...` passed.
- Production frontend and embedded backend builds passed, including SPA bundle
  verification, strict manifest verification against the binary and the
  embedded web package tests. These are local candidate artifacts, not a
  published release.
- Sensitive-file scan and staged whitespace validation passed.

Live Linux Ipv6 egress tests require a dedicated bound address and were not run.
No production database or external-provider payment transaction was exercised.

## Deployment Boundary

There are no new database migrations between upstream v2.4.23 and v2.4.24.
Existing distribution Ipv6 migrations remain unchanged.

The Redis reservation data remains compatible, but v2.4.23 does not check the
new wallet-mutation fence keys. During a later blue/green rollout, use a short
mixed-version interval and avoid wallet transfers, team dissolution and related
balance administration until old instances have drained. Do not claim the new
concurrency protection covers requests still served by the old version.

Review exact upstream URLs before rollout: automatic redirects are now refused,
and deployments with `AllowPrivateHosts=false` must not rely on private relay
destinations. No production configuration, traffic, database or host network
state is changed or validated by this source merge.
