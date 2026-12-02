# Native SmartWS, Account Operations And Refill Beta

Status: implementation in progress, not approved for production.
Branch: `codex/beta-smartws-operations`.
Main baseline: Kedaya 2.4.24, `49c2b603b345ab6a3da7195981a32de95b7c8ca9`.
Transport reference: King `1303d0315292e928e2b42eee67b576cf49f555af`.
Additional references: `yoshub-sub2api` and `sub2api-king-main` checkouts.

This beta is developed in an isolated worktree. All new policies start disabled.
There is no stable tag, production deployment, live credential import or paid
supplier test in this task. Supplier integration tests use controlled mock
servers. Existing main-site behavior must remain compatible with the beta off.

## Ownership Contracts

| Domain | Owns | Must not own |
| --- | --- | --- |
| Account operations | Health definitions and snapshots, error rules, pause/cooldown/recovery, group-scoped API fallback demand, default templates, idempotent delivery admission, events | Supplier selection, purchasing, order budgets |
| Automated refill | Future reserve forecasts, in-flight supply, procurement deficit, budget reservation, supplier routing, durable orders and polling | Account schedulability, clearing pauses, request fallback decisions |
| Upstream management | Supplier address, encrypted credentials, immutable protocol versions, capabilities, catalog and wallet metadata | Procurement/settlement state, existing API upstream login semantics |
| SmartWS | Transport selection, isolated pools, safe pre-dispatch fallback, normalized transport outcomes | Authentication, scheduling, billing, purchasing or account lifecycle |
| Notifications | Delivery channels, templates and delivery history for domain events | Whether health or procurement state transitions run |

`AccountOpsService` remains the existing account notification service. The new
operations coordinator extends the `OpsAutomationService` domain and the account
automation UI; it does not place scheduling inside notification delivery.
Account suppliers appear under upstream management, separately from resold
Sub2API/NewAPI sites. Automated refill has its own rules, manual purchase, orders
and budgets page.

Procurement failover (1208 -> 558669) and request fallback (OAuth -> an explicit
API-key account) have separate configuration, state, ownership and audit events.

```mermaid
flowchart LR
  Gateway[Existing gateway admission and account selection] --> Transport[Native SmartWS or existing HTTP]
  Transport --> Outcomes[Deduplicated terminal outcomes]
  Outcomes --> Operations[Account operations coordinator]
  Operations --> Scheduler[Owned account and group scheduling state]
  Operations --> Snapshot[Versioned health and capacity snapshot]
  Snapshot --> Refill[Future reserve and procurement engine]
  Suppliers[Supplier configuration and protocol templates] --> Refill
  Refill --> Orders[Durable orders and budget reservations]
  Orders --> Delivery[Operations delivery admission]
  Delivery --> Operations
  Operations --> Events[Domain events]
  Orders --> Events
  Events --> Notifications[Existing notification channels]
```

## Boundary Acceptance

- Disabling refill must leave health rules and request fallback running.
- Disabling notifications must not disable health transitions.
- Disabling purchasing stops new paid submissions, not polling or delivery of
  accepted/uncertain orders.
- API fallback capacity never counts as healthy OAuth reserve or removes a
  procurement deficit.
- Expiring accounts may serve current requests while being excluded from a
  rule's future reserve window. The forecast window belongs to refill.
- Full concurrency is temporary load, not evidence of an unhealthy account.
- Missing, expired or failed health/usage reads are unknown, not zero healthy
  accounts and not evidence of recovery.
- One operations snapshot defines health for scheduling and procurement;
  refill must not reimplement a competing health predicate.
- An automated controller may restore only state that it owns. Manual pauses,
  admission pauses, quality checks and other circuit breakers retain ownership.

## SmartWS Contract

The first beta supports HTTP/SSE requests choosing WS upstream after the main
gateway has authenticated, selected a group/account, normalized the request and
applied pricing, service-tier and concurrency policy. Existing native downstream
WS remains available. Cross-request WS continuation is not promised by the HTTP
adapter; requests requiring it keep their existing route.

Port the bounded King `internal/pkg/smartws` implementation and adapt the
transport boundary, not the whole King gateway. Preserve `service_tier`,
reasoning, tools, encrypted history, Codex tool-output compatibility and existing
400 validation. Honor force-HTTP and account/group WS policy. API-key accounts
pointing at King do not become WS-enabled merely because OAuth SmartWS is on.

Connection identity includes trusted group, user, downstream key, upstream
account and execution scope, plus destination, credentials, protocol/session
headers and the resolved proxy. No untrusted header may provide the tenant
identity. Explicit proxy and native Ipv6 source selection must be reused. Native
Ipv6 uses the existing readiness-aware dialer and must fail on an unready source;
it must not silently use a different source or ordinary IPv4.

The independent WS message ceiling remains 16 MiB. Requests of 40-45 MiB retain
their complete HTTP body and use HTTP. Warm and cold admission waits are bounded
separately, without delaying ready sockets or available handshake permits.
Limits are process-local; beta defaults remain conservative and blue/green
aggregate budgets must be reviewed before any future deployment.

Only requests not dispatched, or an explicit rejection proving no execution,
may be safely retried/fallbacked. A failed or interrupted write is uncertain.
Absence of first visible text does not authorize replay. Preserve authoritative
partial usage and explicit upstream errors; do not synthesize successful billing
for an uncertain failure. Fallback HTTP must not re-create bodies or follow
redirects that replay a paid request.

Observe one terminal outcome per account attempt, including HTTP errors, SSE
terminal errors, WS terminal errors and handshake refusals. Response headers,
heartbeats and metadata are not complete success. Pool shutdown belongs after
HTTP draining; hijacked native WS connections retain their separate drain path.

## Health And Request Fallback

Rules explicitly distinguish `consecutive` and `window` counts and trigger at
`count >= N`. Rules are versioned. Complete successful execution resets a
consecutive count; ignored client/content errors do not claim recovery. Default
ignored classes include client cancellation/499, local capacity failure and
request-specific validation/context errors.

Shared persistence atomically deduplicates each attempt, updates counts and
emits an operations event. Counters must remain consistent across blue/green
processes. No scan over historical usage and no heavy write for every SSE frame
is allowed. A bounded outcome queue reports its own degraded state rather than
silently fabricating a healthy snapshot.

Before removing the last healthy OAuth account, the coordinator considers all
affected groups, excluding all accounts in the same pause batch. It enables an
eligible configured API account and updates the owned scheduling state in the
same short transaction. Fallback must pass group, model and protocol filters.
An API account shared across groups may be eligible only in groups with an
active fallback demand; setting its global schedulable flag is insufficient.

Only system-enabled fallback accounts are disabled when every demand is gone.
Manual enablement is never undone. Recovery requires fresh positive health
evidence; unknown data does not close fallback. Unusable fallback is reported
explicitly rather than keeping a known invalid OAuth credential eligible.
Events trigger immediate reconciliation, with a bounded approximately five
second compensation loop. No minute-scale log scan is used for custom errors.

## Supplier Protocol Templates

Use one controlled HTTP driver and two immutable built-in protocol presets.
Allow only validated paths, field mappings, units and capability settings, not
executable scripts. A future converter service can implement the same contract.

| Contract | 1208 | 558669 |
| --- | --- | --- |
| Base | `https://pro.llmrefund.com/api/customer/developer/v1` | `https://gptpro.558669.xyz/api/customer/developer/v1` |
| Common endpoints | GET catalog, POST refills, GET refills/{id}, GET refills/{id}/delivery | Same |
| Authentication | Bearer and fixed submission idempotency key | Same |
| Identity | refund-studio/v1 me and keys | Not supported |
| Wallet | Legacy me wallet divided by 100; catalog price already points | Catalog available/reserved already points |
| Delivery gate | succeeded and result_ready | result_ready can coexist with queued, processing or review |
| Real lease | Unix seconds | Unix seconds, RFC3339 or unknown |
| Additional state | Preserve supplier status | Preserve entitlement, billing and delivery version independently |

Supplier credentials use the existing persistent secret encryption facility.
URL/proxy/DNS validation must use main-site safeguards, with bounded responses,
no credential-bearing redirects and no raw delivery credentials in logs, errors,
audit events or ordinary UI responses.

An absent real lease remains unknown. Token `credentials.expires_at` is never a
substitute. Orders without a trustworthy lease are visible as pending admission
or manual review and do not create imaginary future reserve.

## Orders, Budgets And Delivery

Before the first paid network request, persist an immutable local order with
channel identity, protocol version, current quote/version/terms, final submission
body, idempotency key, budget reservation and resolved admission snapshot.
Reserve budgets atomically across rules sharing a supplier wallet. Use decimal
amounts or fixed units, never float arithmetic for reservation authority.

Network calls happen outside database locks and transactions. Workers use
expiring leases with fencing and unique constraints. A crash between submission
and acknowledgement reuses the same order, body and key. Timeouts, 5xx, review and
lost responses are uncertain, not permission to purchase a replacement. A known
task ID is polled; an unknown ID reuses the original submission idempotency key.
Only confirmed failure/unavailability and an enabled procurement rule permit
another supplier. Manual purchases use only the selected channel.

Timeout release and manual unblock remove only demand blocking. The old order
continues polling and retains its budget reservation; old and new orders can
both arrive and charge. The UI must show this explicitly. Supplier, entitlement,
billing, download and admission states remain independent. Poll after the
response using a bounded interval near 20 seconds, respect Retry-After and bound
channel concurrency.

Account operations resolves global OAuth defaults plus explicit refill-rule
overrides into an immutable admission snapshot before submission. Import must
not run `ApplyOAuthDefaults` a second time. Supplier payloads provide validated
credentials and real lease only, never controlled groups, proxy/Ipv6, WS policy,
priority or concurrency.

Delivery admission is idempotent by order and supplier identity. Credential
versions update the same account only after order/identity verification. Updates
must preserve manual group/proxy/settings changes and existing ownership; a
credential refresh does not reset the lease. Unknown lease or invalid identity
enters manual review rather than forcing an unsafe import.

## Multi-instance And Migration Safety

New tables use additive migrations and explicit domain ownership. Do not copy
King's settings blob and session advisory lock around supplier network calls.
All lock acquisition uses a documented deterministic order. Background workers
use durable leases and compare-and-set state transitions; stopping one process
must not clear another process's concurrency slots or state.

The King release observed usage-log deadlocks while old and new processes
overlapped. This is a concrete reason to test two concurrent workers, consistent
lock ordering and rollback of partial operations. This beta does not modify that
unrelated production usage pipeline or claim that shared-DB overlap is risk-free.

## Implementation And Acceptance Checklist

- [x] Verify main/King baselines and create isolated beta worktree.
- [x] Record module contracts and acceptance boundaries before implementation.
- [ ] Add default-off configuration and migrations.
- [ ] Integrate native SmartWS, Ipv6, safe HTTP fallback, observations and drain.
- [ ] Implement operations health counters, ownership, pause/recovery and group fallback.
- [ ] Implement controlled supplier templates and mock contracts for both vendors.
- [ ] Implement durable procurement, reservations, polling, unblock and delivery admission.
- [ ] Add upstream supplier UI, operations controls, refill rules/orders/budgets.
- [ ] Verify backend contracts, concurrent workers, crash recovery and mobile UI.
- [ ] Publish reviewable beta commits and a precise completion/evidence report.

Required tests include 40-45 MiB passthrough, service tier/tool compatibility,
partial usage, uncertain dispatch without replay, cancellation and drain,
native Ipv6 readiness, consecutive/window thresholds and cross-transport dedup,
concurrent last-account pauses, multi-group/manual fallback ownership, lost
supplier replies, quote changes, delayed/versioned deliveries, unknown lease,
shared budgets, worker crashes, disabled-policy compatibility, admin access
boundaries and mobile forms with reachable save/confirm controls.
