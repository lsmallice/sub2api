# Main-site release management

The native administrator menu at `/admin/deployments` polls the restricted host
controller every five seconds while visible. All administrators may read status;
mutations use the existing admin authentication, audit and step-up 2FA middleware.
This controller manages the CAG main site only.

## Operations

The UI follows Prepare, Verify and roll out, and Finalize. Preparing automatically
selects the idle slot; there is no editable target selector. Both automatic rollout
and manual traffic changes require that exact prepared candidate in the host
controller. Requests from old pages with the other slot, or with no candidate,
are rejected before routing changes. Advanced manual traffic controls only the
candidate share and shows the resulting blue/green allocation before confirmation.
Existing-version preparation is disabled in the normal UI. After undoing traffic,
a zero-traffic candidate can be replaced under advanced operations.

- Prepare: download a numeric or `v`-prefixed stable release from
  `lsmallice/sub2api`, verify the checksum and GitHub asset digest, build a pinned
  runtime image, validate migrations read-only, start a zero-traffic candidate,
  publish hashed assets, and update the matching preview slot.
- Traffic: change the target slot's percentage of new requests. Existing
  connections are not replayed. Cohort assignment, HTTP/2, WebSocket upgrade,
  payment, probe and IP-guard routing remain in their existing configuration.
- Automatic rollout: 5, 25, 50 and 100 percent, each observed for 30-1800 seconds
  (default 60). Health failure or more than 10% 5xx with at least 20 requests and
  5 errors pauses progression. Operators can pause, resume, or undo the traffic
  change. This is a coarse guard, not a substitute for business validation.
- Finalize: remove old instances from previews, wait for three zero-connection
  samples, terminate gracefully, then launch one new background owner. The
  target candidate continues serving throughout the handoff. No forced kill.
  A one-hour drain timeout retains instances for a later retry.

Connection counts include keepalive and multiplexed HTTP/2 sockets; they are not
request concurrency. The five-minute counters sample at most the last 16 MiB of
the rollout access log, excluding assets and health probes.

## Request capture

Every managed application receives `SUB2API_CAPTURE_INSTANCE=cag-main-<port>`.
The reserved listener port is the physical capture slot: it survives container
restarts and is distinct from the logical blue/green color. A replacement can
overlap the previous process of the same color, so copying the source instance's
capture identity or using the color alone would conflict with its storage lock.
The shared persistent `/app/data` mount keeps each physical slot's UUID and data
under `request-captures/cag-main-<port>`; `free_port` excludes occupied listeners.

This provisions storage without enabling any capture setting or task. Use the
serving slot's existing `blue.2jarvis.com` or `green.2jarvis.com` management entry.
The UI binds operations to the discovered UUID using `X-Capture-Instance`.
During a deployment the preview can move to a replacement; refresh the page to
select its UUID instead of retrying a stale instance binding. Retired physical
slots are retained for recovery and require explicit retention cleanup as
described in `deploy/request-capture.md`.

## Deployment boundary

Run `controller.py` as a root-owned systemd service using the supplied unit and a
root-only configuration. It binds only a Unix socket; app UID 1000 receives
access to `/run/sub2api-deploy/control.sock` through a read-only directory mount.
Set `DEPLOYMENT_CONTROL_SOCKET` to that path in both application instances.
Never mount the Docker socket in the app. The host controller accepts fixed,
typed operations; no arbitrary command, URL, image or filesystem path is accepted.

`bootstrap_cag.py` captures the verified 2.4.11 baseline once without changing
traffic. Install it only after verifying the live slots and paths. Existing
root-owned deployment scripts remain available for recovery, but do not run them
concurrently with the controller. An external routing change is detected by
file hashes and disables mutations rather than overwriting it.

New GitHub archives include `web/index.html` and `web/assets/*` so open browsers
retain both releases' hashed chunks. Older archives without these resources
cannot be prepared through this menu. A version with pending or incompatible
database migrations is blocked before startup: perform and verify an explicit
migration rehearsal and backwards-compatibility review before applying those
migrations outside the controller. There is deliberately no automatic SQL
rollback or migration-approval button.

## Recovery

State, permanent idempotency records, routing before/after journals and private
process logs live in the root-only state directory. A controller restart marks a
running job interrupted and never blindly repeats an uncertain operation.
Inspect Docker, the routing journal and state before reconciliation. The
background-owner startup reservation fences uncertain Docker outcomes; never
delete it without checking for an already-running owner. Never restore an older
Ipv6 allocation counter, billing data or user data as a deployment rollback.

During a canary, undo restores the original traffic share. After finalization,
rolling back code requires preparing the earlier validated release again. State
files and retained containers are not automatically pruned by this first version.

## Validation

`python3 -B -m unittest discover -s deploy/bluegreen -p 'test_*.py'`

Backend tests cover the Unix bridge, actor attribution, input rejection and
step-up policy. Frontend tests cover explicit confirmation, stale status,
idempotent retries and polling cleanup. The localhost console preview provides
synthetic status under `/admin/deployments` and never invokes a real controller.
