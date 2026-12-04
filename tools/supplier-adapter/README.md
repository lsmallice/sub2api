# supplier-adapter

A translator that presents the sub2api **supplier-v1** contract on top of the
two account vendors this site buys from. The main site talks only to this
process; the vendor credentials never reach it.

## Why it exists

`sub2api` accepts exactly one supplier document. The vendors speak a close but
not identical dialect:

| supplier-v1 expects | the vendors send | the adapter does |
| --- | --- | --- |
| `catalog.reserved` | absent | reports `0` (or `held/100` from the account endpoint) |
| `items[].service == refill` | also `recharge` | drops non-refill rows |
| decimal strings for money | JSON numbers | converts the literal verbatim |
| `submit` answers 200/201 | answers 202 | answers 200 |
| job carries `entitlement_status`, `billing_status`, `delivery_version`, `email` | does not | derives them, or reads the identity from the delivery document |
| delivery is `sub2api-data` v1 bound to `order_id` + `delivery_version` | omits both | injects them; wraps a CPA object when the vendor sends one |

Nothing is cached and no order is retried here: the `Idempotency-Key` is
forwarded unchanged, so the vendor stays the single source of truth.

## Configuration

| variable | meaning |
| --- | --- |
| `ADAPTER_LISTEN` | comma-separated listen addresses, default `127.0.0.1:18208` |
| `ADAPTER_TOKEN` | optional; when set, the main site must send exactly this bearer |
| `ADAPTER_VENDORS` | comma-separated vendor names, e.g. `1208,558669` |
| `VENDOR_<NAME>_BASE` | vendor developer API root |
| `VENDOR_<NAME>_KEY` | optional vendor key; when empty the presented bearer is forwarded |
| `VENDOR_<NAME>_HELD_PATH` | optional account endpoint used for `reserved` |

### Bearer handling

The main site encrypts the **vendor's own API key** in each supplier
connection, so the default deployment keeps no credentials on this host: the
adapter forwards whatever `Authorization: Bearer` the site presents to the
vendor, and one connection carries the key for `1208` while the other carries
the key for `558669`. Setting `VENDOR_<NAME>_KEY` overrides that, which is
useful if the site should carry a value unrelated to the vendor key.

Requests with no bearer are answered `503 vendor_not_configured` rather than
being forwarded anonymously.

Two listen addresses are deliberate: sub2api derives its shared budget wallet
from the supplier **origin**, so two suppliers on the same port share one
ceiling. Giving each its own loopback port keeps the budgets separate.

## Endpoints

For every `vendor` in `ADAPTER_VENDORS`:

```
GET  /{vendor}/catalog
POST /{vendor}/refills            (Idempotency-Key required)
GET  /{vendor}/refills/{id}
GET  /{vendor}/refills/{id}/delivery
GET  /healthz
```

## Build

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o supplier-adapter .
```
