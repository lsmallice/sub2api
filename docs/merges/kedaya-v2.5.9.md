# Kedaya v2.5.9 integration

The starting point is AI2Jarvis 2.5.3 (cc8a08ebc). The two upstream release
commits are 1b262ea94 (2.5.8) and 095f1047c (2.5.9). The source version follows
the upstream VERSION-only sync a4170693b. This is a source merge, not a release.

## Merge priorities

- Keep the [blue/green controller](../../deploy/bluegreen/README.md), deployment
  console and own-repository updates. Both the default AMD64 and multi-platform
  archives must contain the binary and the web assets. Keep per-slot capture,
  request auditing on serving canaries and a single background job owner.
- Use Kedaya's proxy resolver, request transport and per-tenant proxy tests.
  Keep the native IPv6 allocator and OAuth defaults on the main site. The IPv6
  wrapper forwards subsite queries and transactions to the scoped repository.
  Random and least-used selection exclude tenant proxies and dedicated sources.
- Keep AI2Jarvis branding, same-origin documentation and the Infinite Canvas
  visibility switch for sidebar and dashboard shortcuts. It hides links, not
  the underlying route.
- Use upstream capability and route classifiers before the local request error
  guard. A genuine capability mismatch may select a different account; invalid
  client parameters do not count against account health. Keep the existing
  fixes for historical recharge attribution, account rate sync, wallet grouping,
  administrator access, group grants and mobile date selection.

## Deployment boundary

The local PostgreSQL rehearsal started from the 2.5.3 schema. The 2.5.9
validator reported 11 pending migrations (478-488). After migration both
binaries passed read-only migration checks, and reapplying was idempotent.
This is not a rehearsal of production data or production privileges.

Before a release, back up and rehearse against a production snapshot. Review
duplicate subsite quality checks before 480: it backfills ownership and disables
duplicate quality plans per account. Check the concurrent indexes in 479, 481
and 483 and application role grants in 486-488. Keep previous migration files,
including 369, 370, 900001 and 900002. Do not move the migration cursor manually.

Only prepare a zero-traffic candidate after migration validation. Check the
embedded frontend manifest, administrator release controls and bound IPv6 on
Linux, then use the controller's 5%, 25%, 50%, 100% progression. Drain old
connections before handing off the background jobs. A traffic rollback is not
a rollback of user balances, scheduled plans or other business data.
