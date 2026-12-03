# Beta Operator Acceptance

This branch is a development beta. No production rollout or stable release is
part of this change. Use a disposable database, test credentials and mock
suppliers. Never reuse a production database merely to preview the interface.

## Entry Points

| Page | Scope |
| --- | --- |
| `/admin/upstream-monitor?tab=suppliers` | Standard supplier endpoints, encrypted keys, quotes and wallet budget |
| `/admin/ops-automation` | Existing OAuth defaults, proxy/Ipv6 and WS account defaults |
| `/admin/ops-automation/health` | New-account admission, request health, credential inspection and quality checks; all expanded on one page |
| `/admin/ops-automation/scheduling` | Concurrency/ranking policies, OAuth preference and designated API emergency takeover |
| `/admin/ops-automation/events` | Account operations event history |
| `/admin/account-procurement` | Procurement rules, manual purchases, forecasts, orders and budget |
| `/admin/account-ops` | Notification channels, selectable event types and delivery records |
| `/admin/settings?tab=gateway#settings-native-smartws` | Startup-managed native SmartWS configuration |
| `/admin/connections?tab=smartws` | Current process native SmartWS pool diagnostics |

The sole account-automation workspace has four tabs: defaults, health/inspection,
scheduling/fallback, and events. Health has no nested tab or collapsed sections.
Admission is a health check before first scheduling, not a template parameter.
Legacy health and credential-inspection URLs redirect with query and hash intact.
All routes share the page instance and preserve drafts when switching tabs.
Each save sends only its section's edits plus the last saved values of other
sections; it must not activate an unsaved policy from a different section.
Credential inspection retains its independent settings and
worker cadence: valid credentials alone do not grant complete-request health
evidence or clear a manual or operations pause. Procurement remains separate.

OAuth preference orders already-eligible candidates and never enables an API
account. Emergency takeover controls designated API accounts by group demand.
Health rule groups select account applicability; a resulting pause is account-wide.
The minimum pause interval is not an automatic restoration timer: verified success
and an explicit recovery action are required. No lifecycle policy changed in this
navigation revision.

New suppliers use the fixed [Account Supplier Protocol v1](../../frontend/public/protocols/account-supplier-v1.md).
The supplier hosts the API; incompatible protocols belong in an external adapter.
There is no vendor selector or editable field/path mapping in the console. Legacy
connections cannot place new orders, but encrypted original-order snapshots retain
their old driver so reconciliation is not interrupted. No existing connection is
silently reinterpreted as the new protocol.

Supplier and procurement mutations use the existing administrator step-up gate.
Read-only metadata endpoints do not return secret credentials. Machine keys and
non-administrators cannot operate this beta. Purchase confirmation is separate
from configuring or reading a supplier.

## Separate Switches

All new strategy switches default off. Health observation can run without
enabling automatic pauses. Health actions and request fallback run independently
of procurement and notification configuration. Turning off purchasing prevents
new submissions but retains reconciliation of previously started orders. Turning
off the shared background worker on a canary is different: that process leaves
order polling to the other worker process.

Start by configuring suppliers while leaving purchasing off. Review current
quotes and terms. Configure OAuth admission defaults and explicit rule overrides
before enabling a procurement rule. A rule save validates settings without
creating an order or allocating an Ipv6 source.

Preparing an order freezes the selected defaults and proxy/Ipv6 intent without
reserving a real address. The accepted durable order is bound through account
operations; actual automatic Ipv6 allocation belongs to delivery admission and
uses that order's stable identity. An unavailable allocation leaves admission
pending, with no silent direct-connection fallback.

Manual purchase selects exactly one supplier and a current quote. A stable
request ID makes an HTTP retry refer to the same local order. The server checks
the price/version/terms digest again and reserves the shared wallet before a
worker can submit. A quote change requires another review.

## Order States

Supplier task status, entitlement, billing, download and admission are separate.
`review`, timeouts and server errors are unresolved outcomes, not proof that a
purchase failed. The engine polls the known task or retries the original request
body and idempotency key. It does not create a substitute from a network error.

Unblocking an order releases only its demand blocker. Polling continues and its
reserved budget remains held. Both the original and a later order can arrive
and be charged. The UI requires an explicit acknowledgement of this consequence.

Unknown real rental expiry requires review. A credential token expiry is never
used as the rental expiry. When the existing admission policy requires account
verification, an imported account remains `pending_admission` and retains its
demand blocker until verified. Repeated delivery versions update the same
account without changing operator-managed groups, proxy, concurrency or lease.

Verification is automatic when required by the frozen admission policy. The
operations worker claims only accounts whose exit is ready, uses the frozen
model and current bound exit, and requires both a complete successful response
and the expected answer. A lost lease, changed credentials/exit/pause token,
observation epoch change or new failure keeps the account pending. Procurement
continues to read that result; it cannot grant health or remove quarantine.

Wallet budgets are conservative per supplier origin. Different aliases and keys
on one origin share a budget so aliases cannot spend the same balance twice.
This may deliberately combine separate vendor wallets on one origin in this
first beta: it does not provide independent customer-wallet accounting. The
origin includes scheme, hostname and port. A later finer-grained wallet identity
must be verified by supplier integration; splitting by API key alone would let
one wallet evade its budget by rotating keys. Budget amounts use exact decimal
arithmetic.

## SmartWS Activation

Native SmartWS is process-gated, in addition to the existing global and account
WS policies:

```sh
NATIVE_SMARTWS_ENABLED=true
NATIVE_SMARTWS_GROUP_IDS=12,34
NATIVE_SMARTWS_READ_TIMEOUT_SECONDS=300
```

`NATIVE_SMARTWS_READ_TIMEOUT_SECONDS` bounds one wait for the next upstream
frame, not the lifetime of a turn: a response that keeps emitting frames runs as
long as it needs, and only a single silent gap fails the request. It defaults to
300 and accepts 1-3600; an invalid value logs
`native_smart_ws.invalid_read_timeout` and keeps the default. The write budget is
`NATIVE_SMARTWS_WRITE_TIMEOUT_MS` (default 60000, accepted range 1000-600000); it
is deliberately separate from the 5s handshake so a governed body of up to 16 MiB
is not aborted on a slow link.

Use test group IDs from the disposable database. Force-HTTP, account WS mode and
an active transport plugin retain their existing precedence. API-key accounts
pointing at King do not automatically become WS accounts. The first native
adapter serves HTTP/SSE Responses requests; it does not promise cross-request
continuation or change the existing downstream WS protocol.

Requests above 16 MiB retain their complete HTTP body. A request that may already
have executed is never automatically replayed because first output is absent.
Partial authoritative usage is retained. Proxy/Ipv6 selection remains the main
gateway's selection; an unavailable Ipv6 source does not silently switch to IPv4.

Read-only process diagnostics are available at
`GET /api/v1/admin/gateway/native-smartws` (the former
`/account-operations/transport` endpoint remains compatible). Reading diagnostics
does not initialize the pool. The settings view is read-only: changing native WS
startup gates still requires a deployment, not a settings save. Pool capacities are process-local.
Review aggregate blue/green capacity before any future deployment; do not copy
King's production pool values into this beta without capacity testing.

## Verification Record

The definitive implementation checklist is in
`beta-smartws-account-operations.md`. Test commands, observed results and remaining
limits are recorded there when the integrated beta verification completes.

The account-health navigation reorganization was checked on 2026-12-03:

- 63 related frontend tests passed, including legacy URL redirects, shared tab
  drafts, credential-inspection isolation and unavailable SmartWS diagnostics.
- `go test ./internal/service -run '^TestNativeSmartWS' -count=1`, frontend
  type checking, affected-file ESLint and `git diff --check` passed.
- The isolated local backend was rebuilt. Browser checks at 973px and 393px
  confirmed tab navigation, unsaved draft retention, credential dialog controls,
  refresh placement, gateway settings and live read-only SmartWS status.
- No production settings or suppliers were exercised. Native SmartWS and
  background workers remain disabled in this local acceptance process.
The local preview fixture explicitly uses simulated data and cannot purchase
real accounts. It is an interface review aid, not evidence of a real supplier
transaction or production performance.

Final local UI acceptance on 2026-12-03 used the built backend on `127.0.0.1:18089`
and Vite on `127.0.0.1:4340`, backed by a newly migrated disposable database.
At 393 px width, health custom codes/statuses, supplier settings and procurement
rules saved and reloaded successfully through real authenticated APIs. Secret
fields remained blank, stored keys were preserved, all strategy switches stayed
off and the order list stayed empty. Five mobile screenshots were inspected:
custom matchers, health save, supplier save, rule save and disabled purchase.
The run recorded zero browser errors, supplier quote calls or paid submissions.

The checked-in smoke script requires an explicitly permitted localhost target
and a test administrator supplied through environment variables. Seed a disabled
supplier at `example.com`, a disabled procurement rule and a health rule with an
explicit test group; the health, request fallback and procurement switches must
remain off. The test mutates and reloads these fixture settings only.

```sh
BETA_ALLOW_LOCAL_WRITES=1 \
BETA_BACKEND_UI_URL=http://127.0.0.1:4340 \
BETA_CUSTOM_MATCHERS=1 \
BETA_TEST_EMAIL="$LOCAL_TEST_EMAIL" \
BETA_TEST_PASSWORD="$LOCAL_TEST_PASSWORD" \
node frontend/dev/account-operations-beta-backend-smoke.mjs
```

`PLAYWRIGHT_MODULE` may point to an installed Playwright entry point if it is not
available in the project's Node resolution path. This acceptance does not use a
production account or copy a production administrator's compliance attestation.
The disposable database uses an explicitly labeled local test fixture.
