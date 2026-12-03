# Native SmartWS, Account Operations And Refill Beta

Status: implemented development beta; isolated acceptance passed on 2026-12-03.
Production activation and production capacity acceptance are not part of this delivery.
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

Procurement failover (primary -> backup supplier channel) and request fallback
(OAuth -> an explicit API-key account) have separate configuration, state,
ownership and audit events.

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

The independent WS message ceiling remains 16 MiB, and the package default now
matches it so an operator without an override sees the documented bound. The
gateway validates and prepares the `response.create` frame once from the body it
already read; the pool sends that frame and never re-reads the request body. The
frame is assembled by copying the kept top-level member ranges, so a value is
never decoded into a map and re-encoded: `<`, `>` and `&` keep their bytes and
escapes are never rewritten. A 16 MiB request therefore crosses the body buffer
twice (validate, copy) instead of three times (read, re-read, re-encode).
Requests of 40-45 MiB retain their complete HTTP body and use HTTP. Warm and cold
admission waits are bounded separately, without delaying ready sockets or
available handshake permits.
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

## Standard Supplier Contract

The operator review on 2026-12-03 supersedes the original vendor-preset design.
Every connection uses one fixed `supplier-v1` contract. The main site supplies
the specification and client; third parties implement the server. Incompatible
APIs require an external converter. Vendor names, editable paths, field
mappings, vendor-specific units and adapters for earlier vendor protocols are
not part of connection configuration or of this repository.

The normative contract and complete example payloads are in
[`frontend/public/protocols/account-supplier-v1.md`](../../frontend/public/protocols/account-supplier-v1.md),
also available from the supplier console's API specification link.

| Contract | supplier-v1 |
| --- | --- |
| Base | Explicit supplier or external adapter URL; no vendor default |
| Endpoints | GET /catalog, POST /refills, GET /refills/{id}, GET /refills/{id}/delivery |
| Authentication | Bearer; stable submission Idempotency-Key |
| Wallet | Catalog available/reserved in points; no implicit conversion |
| Delivery gate | result_ready with queued, processing, review or succeeded |
| Real lease | Unix seconds, RFC3339 or unknown; never token expiry |
| Order identity | Full plan/quantity/price/version and independent billing/entitlement |
| Delivery identity | Matching order_id, delivery_version and stable email |

Legacy encrypted order snapshots retain their original driver to reconcile
already-created orders. Existing channel records are not silently converted and
cannot place new orders. The vendor compatibility code is not offered as a
configuration choice for new integrations.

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

Preparation freezes configuration intent and does not allocate an address or
persist an unreferenced admission resource. The durable order owns the prepared
intent. After reservation succeeds, procurement invokes an operations binding
interface; a worker must complete that idempotent binding before submission.
Operations resolves automatic Ipv6 at delivery against the frozen selection,
using the stable order identity. Allocation failure keeps admission pending and
must not silently select direct egress. Retries and a crash between allocation
and admission must recover the same allocation. Procurement never deletes an
operations snapshot or proxy, and a competing preparation loser never releases
resources belonging to the winning order.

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
- [x] Add default-off configuration and migrations.
- [x] Integrate native SmartWS, Ipv6, safe HTTP fallback, observations and drain.
- [x] Implement operations health counters, ownership, pause/recovery and group fallback.
- [x] Implement controlled supplier templates and mock contracts for both vendors.
- [x] Implement durable procurement, reservations, polling, unblock and delivery admission.
- [x] Add upstream supplier UI, operations controls, refill rules/orders/budgets.
- [x] Verify backend contracts, concurrent workers, crash recovery and mobile UI.
- [x] Prepare reviewable beta commits and a precise completion/evidence report.

Required tests include 40-45 MiB passthrough, service tier/tool compatibility,
partial usage, uncertain dispatch without replay, cancellation and drain,
native Ipv6 readiness, consecutive/window thresholds and cross-transport dedup,
concurrent last-account pauses, multi-group/manual fallback ownership, lost
supplier replies, quote changes, delayed/versioned deliveries, unknown lease,
shared budgets, worker crashes, disabled-policy compatibility, admin access
boundaries and mobile forms with reachable save/confirm controls. Admission
resource lifecycle tests also cover rejected budgets, changed health forecasts,
competing callers, identical-order retries and a crash after address allocation.

## Automatic Admission And Evidence Fences

Account operations owns the automatic admission worker. It claims only
`awaiting_verification` accounts through a durable 120-second lease with a
monotonic fence. It uses the model frozen in the order and the currently bound
exit. `awaiting_egress` accounts cannot be claimed or manually recovered.
Each process runs at most one 90-second probe at a time, checking every five
seconds; deferred results retry after 30 seconds and crashed jobs after lease
expiry. The shared background-jobs gate controls where this worker runs.

Observation and shared maintenance are separate halves. Every replica records
the outcomes its own gateway observed; only the gate-selected instance runs the
fleet-wide reconcile loop and persists evidence loss. A blue/green standby
therefore never reconciles shared state or advances the evidence generation on
its own.

The real account tester must provide a strict successful protocol terminal and
the generated quality question must have the expected complete answer. Generic
tester success evidence is suppressed throughout this managed probe. Partial
answers, wrong answers, cancellation and uncertain execution retain quarantine.

Claim captures the database evidence epoch and monotonic failure version.
Completion checks those values together with lease fence, pause token, model,
credentials, bound proxy, account state, group identity and admission phase.
Old-epoch results cannot be relabeled as current success. Current-epoch failures
advance the failure fence even while health still lacks a new successful
baseline, independent of application clock skew. Evidence loss invalidates the
generation for every account at once: an account with only old-generation
evidence reports `unknown` until a complete success is observed in the current
generation, so a dropped failure can never leave an account looking healthy. A valid successful commit
establishes the current health/verified epochs and clears obsolete counters.
It consumes only the admission marker, never a manual or other-owner pause.

Account and fallback locks precede the bound proxy check. Proxy checks use
`FOR SHARE NOWAIT`: edits and proxy expiry can lock in the reverse order, so
contention rolls back the entire short transaction and retains pending state.
The proxy identity is read under the shared lock until commit. No network work
or retry sleeps occur while database locks are held.

## Integrated Verification

The final schema includes migrations 400-403. Earlier intermediate verification
databases are not the acceptance result below.

| Verification | Observed result |
| --- | --- |
| Fresh PostgreSQL full migration and cross-domain integration | 462 migrations; 6 groups / 12 scenarios passed on `beta_integration_20261203_verify8` |
| Concurrent pause/recovery with shared API fallback | 16 pauses + 16 recoveries; 1,108 committed-state samples without an availability gap or ownership leak |
| Admission worker and actual account-test/SSE chain | Correct answer, wrong complete answer, partial answer and cancellation passed with only fake upstream responses |
| Admission repository concurrency | Epoch and failure fences, two claimers, expired lease, manual changes, proxy edit/expiry contention and protected commit window passed against PostgreSQL, including race checks |
| Operations and delivery lifecycle | Default off, custom rules, ownership, encrypted fallback model selection, resource-free preparation and stable delivery allocation passed |
| Supplier/procurement | Supplier-v1 contract, budgets, lost replies, binding/crash recovery, quote changes, disabled purchasing, delayed/versioned delivery and unblock passed with mocks and PostgreSQL |
| SmartWS | Pool and service race tests passed; large-body HTTP, safe rejection, uncertain dispatch, partial usage, tenant identity, tier/tool compatibility and Ipv6 readiness covered |
| Linux transport | SmartWS suite executed in Linux Docker, including socket settings for direct and supported proxy paths |
| Hijacked WS drain | Socket and final bookkeeping drain, deadline cancellation and new-upgrade rejection passed under race detection |
| Admin security and notifications | JWT/admin/step-up route checks, secret-free audit, and concurrent deduplicated notification projection passed |
| Built server API smoke | 18 authenticated requests passed on a fresh local database; no supplier calls, no orders; switches stayed off |
| Frontend | 101 related tests and 2 preview contracts passed; full typecheck/build, embedded UI generation and lint passed; mobile actual-save smoke recorded in `beta-operations-acceptance.md` |

Representative reproducible backend checks (use disposable local databases):

```sh
ACCOUNT_OPERATIONS_TEST_DSN="$LOCAL_TEST_DSN" GOMAXPROCS=4 \
  go test -race -p 2 ./internal/repository ./internal/service \
  -run '^TestAccountAdmission(ProbePostgres|Worker)' -count=1
SUB2API_TEST_POSTGRES_DSN="$FRESH_INTEGRATION_DSN" GOMAXPROCS=4 \
  go test -p 2 -tags integration ./internal/repository \
  -run '^TestBetaOperationsIntegration' -count=1 -v
GOMAXPROCS=4 go test -race -p 2 ./internal/pkg/smartws -count=1
GOMAXPROCS=4 go generate ./cmd/server
GOMAXPROCS=4 go build -p 2 ./cmd/server
```

## Remaining Beta Limits

- Request fallback supports OpenAI HTTP Responses/Chat. Anthropic Messages and
  Gemini generation are observed for health, but their API fallback is not added.
- Existing downstream native WS remains compatible and drains on shutdown, but
  per-turn operations observation and cross-request continuation are not added.
- Custom rules require explicit group IDs and bounded exact codes/statuses;
  there is no empty-group wildcard, message regex or script execution.
- The nonstream observer's 64 KiB budget cannot prove success for larger replies.
- Wallet budgeting is conservative per scheme/host/port. Distinct supplier
  customers on the same origin share the budget in this beta; it is not verified
  independent-customer wallet accounting.
- Failure coordination uses a shared database coordinator and each reconciliation
  is bounded to 2,000 accounts. Production 6,000 RPM, blue/green aggregate capacity,
  real supplier contracts and real external Ipv6 routing have not been load- or
  live-tested. No production deployment, real purchase or stable tag was made.
