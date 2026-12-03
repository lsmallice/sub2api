# Account Operations Beta UI

This worktree provides actual admin API clients and views. The normal Vite app
uses the existing authenticated `apiClient`; the console preview is a separate,
localhost-only synthetic read model. No supplier purchases or production writes
are part of this UI verification.

## Routes

| Domain | Route |
| --- | --- |
| Health observation, health rules, recovery, request fallback | `/admin/ops-automation/health` |
| Supplier credentials, protocol presets and catalog | `/admin/upstream-monitor?tab=suppliers` |
| Refill rules and forecasts | `/admin/account-procurement?tab=rules` |
| Explicit manual purchase | `/admin/account-procurement?tab=purchase` |
| Orders and unblock confirmation | `/admin/account-procurement?tab=orders` |
| Shared wallet budgets | `/admin/account-procurement?tab=budgets` |
| Existing notification settings and history | `/admin/account-ops/rules`, `/admin/account-ops/records` |

All routes require the existing full administrator authorization. Supplier and procurement mutations
use the existing step-up flow. Page-load metadata requests use silent step-up
reads. Health configuration and recovery use the same authorization as existing
account automation, without adding a new step-up requirement.

## Local Preview

From `frontend`, run `node dev/serve.mjs --port 4339`. Open
`http://127.0.0.1:4339/__preview/admin` once, then use the routes above.
The title and existing console preview identity identify synthetic data. The
new fixtures live in `account-operations-beta-fixtures.ts`; their write routes
remain rejected by the preview server. No live supplier credentials are needed.

Normal development against an isolated backend uses the regular Vite server,
for example `VITE_DEV_PROXY_TARGET=http://127.0.0.1:8089 pnpm dev --host 127.0.0.1
--port 4340`. Use only the isolated backend and its test administrator. Normal
development does not load the synthetic preview fixtures.

The health page exposes SmartWS diagnostics only. Process settings such as
`NATIVE_SMARTWS_ENABLED` and `NATIVE_SMARTWS_GROUP_IDS` are configured outside the
UI. The enable flag defaults on, so only `NATIVE_SMARTWS_GROUP_IDS` is required to
activate the transport; set the flag to `false` to keep it off on a host that also
lists groups. The diagnostics read does not activate the transport pool.

## Review Boundaries

- Observation, automatic health actions, request fallback, procurement,
  procurement automation, and notification delivery are separate switches.
- Health rules accept bounded custom `error_codes` and `http_statuses`. Classes,
  codes and statuses are OR alternatives; at least one is required. Codes are
  exact case-insensitive ASCII identifiers, 1-80 characters, up to 32 entries.
  Statuses are integers 400-599 except 499, up to 32 entries. Client cancellation,
  local capacity and explicit content/context exclusions remain authoritative.
- Snapshot reads run every four seconds without replacing unsaved configuration.
  Global snapshot completeness does not override an individual account's fresh
  success evidence. Recovery refreshes the snapshot and retains backend ownership
  and evidence checks. The existing account test modal supplies verified probes.
- Manual procurement uses one chosen supplier, a current quote version and
  digest, and an explicit paid-action confirmation. A session-persisted request
  ID survives response loss and page reload. A confirmed pre-purchase rejection
  requires a new quote review; uncertain responses retain the original intent.
- Orders keep supplier, entitlement, raw and normalized billing, download,
  admission and budget states separate. A linked account is not proof of health.
  `pending_admission` is shown as awaiting verification. Unknown real leases
  remain unknown.
- Unblocking requires a checkbox acknowledging that the original order keeps
  polling, keeps its reservation, and may charge alongside later purchases.
- Order pagination sends both timestamp and ID cursors. Other bounded read
  models have local paging. Secrets are write-only and never copied into forms
  from read responses.
- Supplier concurrency is limited to 1-4. The supplier editor and budgets page
  explain the beta wallet boundary: scheme, host and effective port determine
  one shared ceiling, reservations and spending across different customer keys.
  Independent customer wallets on the same origin are not supported.
- Purchase fixes admission settings, not an allocated IPv6 address. Resource
  allocation is deferred until actual delivery. Order details show the separate
  binding state and timestamp when provided. Egress-pending and unavailable
  reasons remain distinct from verification; account ID zero does not imply
  admission or expose a non-existent account's verification action.

## Checks

Focused tests are in `src/views/admin/__tests__/AccountOperationsBeta.spec.ts`
and `src/api/__tests__/accountOperationsBeta.spec.ts`. They cover disabled gates,
permissions, save/reload, snapshot polling and completeness, quote rejection,
lost responses, persistent idempotency, order cursors, pending admission,
unblock confirmation, and credential preservation. Existing notification,
upstream and automation suites also cover the changed integration points.

The read-only browser smoke script is `dev/account-operations-beta-smoke.mjs`.
It accepts `BETA_PREVIEW_URL`, `BETA_SCREENSHOT_DIR`, and optionally an absolute
`PLAYWRIGHT_MODULE` module path when Playwright is supplied by a host runtime.
It checks six routes at 1440px and 393px, dialog save/confirmation reachability,
default-off purchasing, overflow, and page errors. It explicitly scrolls the
app's inner container to the health save/test/recovery buttons and checks recovery
confirmation without submitting. It does not submit forms.

`dev/account-operations-beta-backend-smoke.mjs` is a separate real-backend check.
Use only a disposable local database with a disabled `example.com` supplier and
a disabled refill rule already seeded. Run the normal Vite app or built Vite
preview with `VITE_DEV_PROXY_TARGET` pointing at that backend. Set
`BETA_BACKEND_UI_URL=http://127.0.0.1:4340`, `BETA_ALLOW_LOCAL_WRITES=1`, and pass
the test administrator via `BETA_TEST_EMAIL` / `BETA_TEST_PASSWORD`. It modifies
only health configuration and disabled supplier/rule metadata, reloads the
actual API values, checks write-only credentials and confirms orders remain
empty. It aborts catalog and paid-order requests. It accepts the same screenshot
and Playwright module flags as the read-only script. Credentials are never
written into source or screenshot output.
Set `BETA_CUSTOM_MATCHERS=1` with a rebuilt backend and a seeded disabled health
rule with an explicit group. The final 2026-12-03 smoke used a fresh migrated
database and this flag: exact custom codes and HTTP statuses persisted through
save and reload at 393 px, along with the disabled supplier and refill rule.
Five screenshots were inspected, with no overflow or unreachable save controls,
no browser errors, no supplier quote calls and no paid submissions. Automatic
admission and resource lifecycle were separately tested through the real backend
services and PostgreSQL integration harness; the UI smoke does not substitute
for those tests.
