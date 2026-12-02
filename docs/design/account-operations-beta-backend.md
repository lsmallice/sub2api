# Account Operations Beta Backend

This implements the ownership contract in `beta-smartws-account-operations.md`.
All three switches default to false: `observation_enabled`, `health_enabled`,
and `request_fallback.enabled`. Observation alone collects evidence and never
pauses accounts. Neither procurement nor notifications control these switches.

## Wiring

- `repository.NewAccountOperationsRepository(db, accounts)` returns
  `service.AccountOperationsRepository`.
- `service.NewAccountOperationsService(repo, settings, groups, proxies)` creates
  the independent coordinator. `Start()` and `StartGateway()` run its bounded
  queue and five-second compensation/config refresh; `Stop()` drains outcomes.
- Register `handler.AccountOperationsObserver(engine)` separately from the
  existing `OpsAutomationObserver` ramp middleware.
- Wire `gateway.SetNativeSmartWSObserver(engine.ObserveNativeSmartWSOutcome)`.
  The transport's `ObservedNativeSmartWSOutcome` marks an actually handled
  attempt; HTTP fallback remains owned by the normal response observer.
- Wire `tester.SetAccountOperations(engine)`. Explicit connectivity tests use
  the existing strict terminal parser when health observation is on or the
  account has an owned pause. Header-only, DONE-only, synthetic and incomplete
  test responses do not create positive recovery evidence.

## Admin API

`admin.NewAccountOperationsHandler(engine)` provides `GetConfig`, `SaveConfig`,
`Snapshot`, `Events`, `Recover`, `Engine`, and `Stop`. All methods require a full
administrator; the parent registry additionally enforces existing step-up rules.

| Method and route | Contract |
| --- | --- |
| GET `/admin/account-operations/config` | `AccountOperationsConfig` |
| PUT `/admin/account-operations/config` | Same DTO including expected `revision`; returns incremented revision; stale writes return 409 |
| GET `/admin/account-operations/snapshot?group_ids=1,2` | `AccountOperationsSnapshot`; OAuth-only accounts and separate API fallback demands |
| GET `/admin/account-operations/events?before_id=0&limit=50` | Array, descending ID; next page uses the final ID; limit 1-200 |
| POST `/admin/account-operations/accounts/:id/recover` | `{ "pause_token": "...", "confirm": true }`; 409 for stale ownership, 400 for missing valid evidence |

Canonical JSON fields are defined in
`backend/internal/service/account_operations_types.go`. `known=false` means
some account evidence is absent/stale or the observation queue lost evidence.
It never means zero healthy accounts. Full concurrency is not a health failure.
Real lease is reported separately; the procurement forecast owns its horizon.

Health rules accept `error_classes`, optional `error_codes`, and optional
`http_statuses`. At least one list is required; the alternatives are OR-ed and
one attempt still increments a rule only once. Codes match case-insensitively
and exactly, with at most 32 identifiers of 1-80 ASCII letters/digits/`_`/`-`/`.`.
Statuses accept at most 32 values from 400-599 except 499. Explicit client
cancellation, local capacity and request/content errors always remain excluded,
even when a custom condition matches. Generic unclassified 4xx responses remain
request errors; an explicit credential code can establish account attribution.
HTTP/SSE use structured `error.code` (or `error.type` when code is absent), and
native upstream WS uses its bounded terminal error code. Unknown envelopes do
not become failures just because a rule exists. Codes are matched in memory;
operations persistence contains the normalized class and rule result, never a
raw message, response body or token. Arbitrary message substrings/regex/scripts
are not supported by this beta.

Recovery requires a successful strict test started after the owned pause,
within the freshness limit, after any recorded failure, and after cooldown.
Removing the operations marker never changes a manual `schedulable=false` or
another controller's pause. Disabling policies does not silently remove health
pauses. A normal successful request can refresh health but cannot impersonate
an explicit recovery test.

## Transactions And Ownership

Migration 400 adds independent config, health, counter, deduplication, fallback
demand, event, admission snapshot and delivery tables. Failure/transition
transactions use the operations config row as a coordinator mutex. No network
call happens under this lock. Counters and request-attempt uniqueness commit
with owned pause/fallback changes and scheduler outbox events. Complete successes
reset consecutive counters; ignored failures do not. Thresholds trigger at N.

Full successes take a shared config lock and lock only their own account, so
successes for different accounts and replicas can commit concurrently without
locking fallback targets. Every complete success remains durable and resets a
preceding consecutive streak atomically; successes are not sampled or dropped.
An unchanged healthy success skips counter reads/writes and scope reconciliation.
A meaningful success commits first, then reconciles in a new coordinator
transaction without any lock upgrade. This permits a brief conservative delay
in withdrawing fallback; a concurrent pause is re-read before withdrawal.
Failure thresholds still commit pause plus fallback projection atomically.
Timestamps are compared and persisted at PostgreSQL microsecond precision so
delayed successes cannot reset a later failure through rounding differences.
An observation-loss epoch invalidates both consecutive and window evidence.
The epoch is a database generation, not a comparison between gateway and SQL
clocks. HTTP/SSE, native upstream WS and manual probes capture the cached
generation before execution and retain it through completion. Old generations
cannot update evidence even when their timestamps are ahead. Replicas refresh
within five seconds, and the replica persisting a loss refreshes immediately.
Failures during that uncertainty never trigger a pause; only a complete success
after the epoch starts a new empty counter baseline. Its completion time also
fences delayed outcomes from before that baseline. Lost observations remain unknown in
snapshots until positive evidence returns; expired failure evidence is unknown
as well. A second queue overflow during epoch persistence remains pending.
Accepted current-generation failures atomically advance a monotonic
`failure_version`, including when health is still unknown after observation
loss. Success never resets that version, and duplicate/old-generation events
never advance it. Admission probes can fence completion against this version
without depending on gateway clocks.

This is a conservative beta strategy, not a measured production throughput
guarantee. A terminal outcome with observation enabled still performs a durable
transaction. Full scope reconciliation occurs on meaningful health changes,
threshold crossing, configuration changes and the compensation tick, not on
every successful request. Each reconciliation is capped at 2,000
accounts and each config at 100 rules/targets. Larger scopes fail explicitly.
High-rate load testing and further partitioning of failure coordination remain
prerequisites before enabling this policy on a production gateway.

Health pause uses `extra.account_operations_pause`; delivery quarantine uses
`extra.account_operations_admission`. System-enabled API fallback uses
`extra.account_operations_fallback.scopes` with explicit group/model/protocol
allowlists. Manual API accounts retain their existing scheduling semantics.
Same-value generic account saves preserve these markers. The existing
`accounttimer.ManualIntent` transaction marks explicit manual toggles, including
same-value enable actions, so they can transfer fallback ownership. A manual
disable remains effective across unrelated policy revisions. An operator must
explicitly enable it again; saving health settings never clears that ownership.
Shared system fallback is disabled only when all scopes disappear.
Other controllers changing the system fallback switch retain a scope guard with
external ownership; operations updates its scopes without overriding that
controller's switch. Only explicit manual enablement releases the scope guard.

Beta request fallback is restricted to OpenAI HTTP Responses and Chat
Completions. Scheduler candidate, sticky/group and model eligibility enforce the
scope and fail closed when request context is absent. Existing native downstream
WS is unchanged and does not receive this fallback; per-turn health observation
for those long-lived connections is not implemented. Upstream SmartWS terminal
results, handshake errors, HTTP errors and bounded SSE error envelopes are
observed, including Anthropic Messages and Gemini generateContent /
streamGenerateContent terminal outcomes. Unsupported/unknown error envelopes are ignored rather than treated
as account failures. Nonstream responses beyond the observer's 64 KiB metadata
budget cannot prove success through this observer alone.

## Delivery Contract

- `ValidateAdmission(ctx, AdmissionOverrides)` checks settings/groups/proxy
  without allocating IPv6 or persisting snapshots. Use for rule saves.
- `ResolveAdmission(ctx, AdmissionOverrides)` resolves enabled global OAuth
  defaults plus explicit overrides once, including proxy mode, a fixed proxy ID
  or frozen IPv6 prefix/interface intention, and admission policy. It returns an
  immutable value without persisting anything or allocating a source address.
- `BindAdmission(ctx, orderID, AdmissionSnapshot)` persists that immutable value
  only for an accepted durable order. The unique order ID and identical JSON
  make crash/retry binding idempotent; changed order content conflicts. The
  procurement worker binds before submission and recovers after a crash from its
  saved order snapshot. Rejected budgets, stale health and reservation losers
  have no persisted operations snapshot and no address allocation.
- `AdmitDelivery(ctx, DeliveryAdmission)` accepts only verified order/identity,
  the saved snapshot ID, credentials, real lease and monotonic delivery version.
  It bypasses generic CreateAccount and therefore does not reapply defaults.

Delivery requires the existing account at-rest encryption facility to be enabled.
Unknown/expired real lease returns `review`, not token-derived imaginary expiry.
Allowed numeric token expiry/identity scalars are normalized without treating
them as a lease. Supplier fields cannot set proxy, WS policy, groups or models.

For fixed/automatic egress, the first valid delivery atomically creates the
account and delivery record with an owned `awaiting_egress` quarantine before
resolving the route. Stable `operations-order:<digest>` allocation identity is
persisted on that account. NativeIPv6Controller uses its persistent idempotent
allocator; retries after lease creation, readiness failure or SQL proxy creation
reuse the same address. Prefix/interface must still equal the frozen pool.
No allocation or network work holds the account SQL transaction open. Binding
the proxy and clearing/changing the quarantine commits atomically afterward.
Allocation failure returns `pending_admission` with an account ID and leaves
scheduling and direct probes blocked. The pending account and delivery retain
ownership even across a process crash; no proxy garbage collector is required.
Operator-selected proxies are never deleted. A manual proxy change conflicts
with automatic binding instead of being overwritten.

If the snapshotted global OAuth admission policy requires validation, first and
repeated deliveries return `pending_admission` with the same account ID until
strict test + owned recovery clears the marker. Procurement must retain demand
blocking and continue admission polling. Once the marker is gone the same
delivery returns `admitted`. Without that policy, a valid delivery is admitted
but starts with unknown health until observed/tested. New credential versions
update only credentials and invalidate prior health/counter evidence, preserving real
lease, settings, group/proxy changes, and pause ownership. Same-version different
credentials or cross-order reuse of an identity is rejected. Once egress is bound,
credential versions never re-resolve the frozen pool or replace an operator's
current proxy, even if the original allocation pool is unavailable later.

The manual strict-test/recovery path remains available. The integrated leased
admission bridge claims only `awaiting_verification`, uses the frozen model
with `runLocalQualitySample`, and recovers only after full terminal plus answer
validation. Generic tester evidence is suppressed for those managed probes.
Completion compares the lease/fence, pause token, observation generation,
failure version, credential/proxy fingerprint and current manual state before
consuming its owned marker. `awaiting_egress` is never eligible for a test or
recovery. This bridge is separate from health observation switches and does not
consume the old admission controller's marker. Migration 403 owns the probe
jobs; its implementation and integration tests are maintained by the parent.

## Events And Tests

`account_operations_events(id, account_id, group_id, kind, reason, created_at)`
contains only postcommit-readable domain events and bounded reason codes.
Notification projection consumes this durable table independently. Stable kinds:
`health_paused`, `health_recovered`, `request_fallback_enabled`,
`request_fallback_disabled`, `request_fallback_unavailable`,
`request_fallback_unknown`, plus configuration/ownership/delivery events.
Neither credentials nor raw upstream error text is included.

Isolated SQL tests use `ACCOUNT_OPERATIONS_TEST_DSN`, require a loopback host,
create a unique schema and drop only that schema. They use real PostgreSQL
transactions and no supplier or model network calls. Run:

```sh
GOMAXPROCS=4 go test -p 2 ./internal/service ./internal/repository ./internal/handler ./internal/handler/admin -run TestAccountOperations -count=1
```

Set `ACCOUNT_OPERATIONS_TEST_DSN` to the disposable local database to include
the repository tests. Unit coverage also checks default-off queue behavior,
consecutive/window thresholds, ignored outcomes, native error classification,
SSE terminal validation, scope gates and immutable admission resolution. SQL
regressions hold the coordinator's shared config lock and an unrelated fallback
account lock while three ordinary successes complete, proving the success path
does not acquire the coordinator mutex or all fallback locks. Custom matching
tests cover exact OR matching, cross-protocol metadata, exclusions, deduplication
and non-persistence of upstream codes/messages.
Generation regressions cover dropped success, incomplete windows, old queued
events with clocks 30 seconds ahead, HTTP/native/manual probes spanning a loss,
and current-generation failures with a slow clock still advancing the admission
failure fence. Tests assert custom content/cancellation exclusions and truncated
Responses/Chat/Gemini output cannot reset a health streak.
