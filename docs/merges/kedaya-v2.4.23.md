# Kedaya v2.4.23 Integration

Upstream release: `v2.4.23`, commit
`6a6e5b47cac88509ceb12b0faaa96820f713d61c`, published on 2026-12-02.
The previous upstream baseline was `v2.4.16`; AI2Jarvis `v2.4.20` was the local
distribution baseline. The two projects have separate release histories.

This merge incorporates 52 upstream commits. The distribution VERSION is
`2.4.23`, correcting the upstream tag's stale `2.4.22` VERSION file. No tag or
production deployment is created by the source merge itself.

## Changes

- Codex Desktop external-context items without call IDs, retained upstream
  status and Retry-After on retry exhaustion, explicit upstream failure billing
  exclusion, and a concurrent Gin context map access fix.
- Reduced gateway allocation and cross-region Redis round trips, pricing-source
  improvements, Gemini tools and cache compatibility, and keyset usage exports.
- EVM scanner RPC reduction, configurable scanning, fixed or OKX C2C USDT
  exchange rates, and payment-provider ciphertext bootstrap validation.
- Subsite branding and OAuth isolation, self-operated accounts and groups,
  invitation rebates, bonus wallets, and model plaza descriptions.
- Official provider status, private GitHub backup storage, group concurrency
  details, personal API-key write scopes, and per-user balance notifications.

## Retained Distribution Behavior

- Full administrator-role access, including secondary administrators.
- Native Ipv6 allocation, account templates, explicit account proxy selections,
  stable source addresses, and bracket-preserving upstream URL normalization.
- Own GitHub update source and blue/green deployment controls, preserved
  concurrency slots and serving-canary request audit behavior.
- Exact owned-payment matching for historical balance records, payment method
  labels, and the optional legacy payment-provider encryption envelope.
- Current-site documentation, configured AI2Jarvis branding, and the Infinite
  Canvas menu switch. Subsites use their own names and origins.
- Mobile date range controls, usage table widths, hidden-by-default response
  IDs, cache-hit percentages, and daily/hourly active-user visibility.
- Trusted literal private origins for account quality checks and local
  reasoning-plan configuration.
- Upstream key reveal in the real alert description slot, explicit copying,
  hiding, and stale-response protection when the selected channel changes.

## Integration Fixes

- Include Ipv6 and deployment messages in the new lazy-loaded administrator
  locale bundles, so their pages and navigation keep translated labels.
- Preserve AI2Jarvis as the main-site fallback while keeping subsite branding
  isolated. Generated client configuration uses the effective site name.
- Preserve Grok proxy lookup error codes during token refresh: shared repository
  outages must not quarantine healthy accounts. Disabled, mismatched or unready
  Ipv6 bindings still stop before invoking the OAuth client.
- Update settings contract fixtures for the Infinite Canvas toggle, mount the
  upstream panel tests with their real store dependencies, and use a scale-aware
  floating-point tolerance only for MaxInt-sized cache-pricing test inputs.

## Validation

Use Node 24.22.3, matching the supported Node 24 line. Node 22 caused false
WebCrypto cross-realm buffer failures; all 65 crypto/reveal tests pass on Node 24
without changes to cryptography code.

- Main and development-console TypeScript checks and frontend lint passed.
- Full frontend suite: 644 files, 6,409 tests passed on Node 24.
- Development-console tests: 52 passed. Blue/green controller tests: 24 passed.
- Go unit tests ran across all packages. The settings contract and two service
  failures were fixed; the entire server package and focused Grok, credential,
  native Ipv6 and cache-pricing regressions passed on rerun.
- `go vet ./...` passed.
- Production frontend and embedded backend builds passed, including SPA bundle
  and embedded asset-manifest verification.
- Sensitive-file scan and staged whitespace validation passed.

Database migrations have not been applied to production or rehearsed against a
production-sized database as part of this source merge.

## Migration Boundary

There are 17 new SQL files numbered 384 through 399. Number 386 has two distinct
filenames, as supplied by upstream. Migrations are identified by their complete
filenames; do not rename historical files or reconcile them by numeric prefix.

The three nontransactional files are:

- `386_drop_usage_logs_request_id_trgm_indexes_notx.sql`
- `390_groups_subsite_id_index_notx.sql`
- `392_accounts_subsite_id_index_notx.sql`

They drop or create indexes concurrently. Transactional migrations include a
five-second lock timeout. Migration 399 defaults existing personal API keys to
read-only; write permission requires explicit strong-authentication approval.

Before deployment, back up affected data, rehearse all migrations against an
isolated database, apply them separately with `-migrate-only`, then start the
inactive slot in schema-validation mode. Preserve production HTTP/2 settings,
native Ipv6 state, concurrency slots and all ingress routes. Transfer background
workers only after the previous serving slot drains. Application rollback must
not reverse payments or restore an old business database.
