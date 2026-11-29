# Account proxy defaults

The proxy management page owns the single automatic IPv6 assignment switch.
OAuth templates contain per-platform proxy selections and OpenAI WS defaults;
there is no second template editor on the proxy management page.

- `proxy_id: null` on creation inherits an enabled OAuth template, then the
  global switch. An unset template proxy follows the global switch.
- `proxy_id: 0` explicitly selects direct egress.
- `proxy_id: -1` explicitly allocates native IPv6. Allocation happens during
  authorization/import or save, never just by opening a selector.
- A positive ID preserves a specific proxy. Editing an existing account does
  not apply new-account defaults. Selecting automatic IPv6 on an account
  already bound to native IPv6 reuses its address.
- Batch automatic assignment allocates independently for each root account.
  Credential shadows continue to inherit their parent.
- All platforms and account types can use native IPv6; an upstream still needs
  reachable IPv6 addresses. Failure never silently switches to direct IPv4.

Authorization returns the reserved proxy ID, reuses it for code exchange and
persists it on the account. Direct reauthorization is represented explicitly
as zero so later global default changes cannot move an existing account.

WS template values use the existing OpenAI implementation: `off`, `ctx_pool`,
`passthrough`, `http_bridge`. Empty preserves account configuration. Other
platforms have no supported WS template setting. This does not add SmartWS.

Migration 369 remains immutable. Migration 370 removes its platform/type
restriction while retaining source ownership, immutability and deletion guards.
No existing account bindings or allocator counters are rewritten.
