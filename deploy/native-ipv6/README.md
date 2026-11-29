# Built-in Ipv6

Accounts on all supported platforms can use a stable local IPv6 address without a separate
proxy service. HTTP, native Responses WebSocket, refresh, quota and privacy
requests reuse the existing account proxy plumbing; `ipv6://[address]` selects
a local source address rather than a listening proxy. SmartWS is separate work.

## Configuration

- `IPV6_PREFIX`: dedicated canonical public /64 through /120; never overlap
  another allocator, King, tenant or host infrastructure addresses.
- `IPV6_INTERFACE`: the host interface receiving that routed/on-link prefix.
- `IPV6_STATE_DIR`: an absolute shared writable directory used by both slots.
- Initialize once using `sub2api -ipv6-initialize` with these variables.
  Missing or corrupt state is an error, not permission to restart numbering.
- Linux host networking is required. Keep different loopback listen ports for
  blue and green. Database/Redis addresses must be reachable from the host.
- Run as UID 1000 with `--cap-drop ALL --cap-add NET_ADMIN`. The runtime image
  supplies iproute2 with `cap_net_admin=ep` on `/sbin/ip` and `/usr/sbin/capsh`.
  Start using `/usr/sbin/capsh --inh=cap_net_admin --shell=/bin/sh -- -c 'exec /app/sub2api'`.
  This preserves the inheritable bit required by iproute2; only the `ip` child
  acquires the effective network capability. Do not apply
  `no-new-privileges` to these instances: it prevents that file capability.
  The application process itself retains no effective capabilities. Keep the
  root filesystem read-only and never mount the Docker socket for this feature.

Ipv6 management owns the revision-checked global automatic assignment switch.
Proxy and WS columns live in the existing OAuth defaults table. A template
can inherit the global proxy default or explicitly select direct/Ipv6/a proxy.
Create, edit and bulk-edit account forms share the same proxy selector. Only
new accounts inherit the global default; editing preserves existing bindings.
An explicit account proxy or direct choice wins. Existing accounts do not move.
Allocation during OAuth/refresh-token import is returned as `proxy_id`; clients
must retain it when creating the account. Account JSON import without a proxy
inherits the default. Scoped uploads retain explicit `proxy_mode=direct`.

## Persistence And Isolation

Both slots use a file lock, atomic/fsynced state and redundant high-water
counters. Address ownership is persisted before NIC mutation. The local
controller runs on every slot even when application background jobs are off.
It checks/restores owned addresses every five seconds and waits for DAD.
New connections require locally verified readiness; there is no IPv4 fallback.
Only public IPv6 destinations are accepted. AAAA support and the provider's
IPv6 routing remain infrastructure requirements.

Migration 369 makes source identities immutable, prohibits automatic proxy
fallback and serializes account binding. A source belongs to one root account;
its credential shadows may share it. Generic proxy import cannot invent managed
addresses. The generic random/least-used proxy pool excludes Ipv6.

This first release retains allocated addresses, including deleted/unbound proxy
records. It neither removes NIC addresses nor reuses them during blue/green
draining. At 8192 allocations it stops issuing new addresses; existing traffic
continues. Retention avoids invalidating in-flight sockets. Automatic retirement
and multi-host allocation are not part of this release.

Back up the entire state directory together with business database backups.
Never restore an older counter over a live prefix. Recover counters from the
newest durable copy before re-enabling allocation. Switching off automatic
allocation does not stop the recovery controller or change assigned accounts.

## Verification And Rollback

Run the nativeipv6 package with the race detector. Repository unit tests include
an isolated PostgreSQL ownership/concurrency fixture (`SCOPED_ADMIN_TEST_DSN`).
`TestNativeIPv6LinuxEgress` is opt-in and requires `IPV6_TEST_PREFIX` and
`IPV6_TEST_INTERFACE`; use a separate test-only prefix. It verifies the source
observed over standard HTTP and the Firefox-fingerprint refresh/quota transport.

Upgrade both slots before enabling assignment. Older binaries cannot serve an
account whose proxy protocol is `ipv6`. After first assignment, rollback traffic
only to a version with native Ipv6 support, or explicitly stop scheduling those
accounts first. Never roll back the database over new balances or orders.

CAG uses `2a02:ae02:18:500:2000::/80` on `bond0`; King owns the separate
`2a02:ae02:18:500:1000::/80`. The test-only range is
`2a02:ae02:18:500:fffe::/112`. Production address initialization and rollout are
managed by `cag_release.py`, with private evidence retained on CAG.

`backup_state.py` is called by the existing hourly CAG business backup. It
captures the complete allocation state under the shared lock and includes the
archive checksum in the existing manifest. Retention remains the latest ten
bundles on CA.
