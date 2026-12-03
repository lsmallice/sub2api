# Happy First Token: downstream first-token accounting

This note records how common downstream gateways decide when the first token
arrived, and whether the prelude this gateway emits on the OpenAI Responses
streaming path is counted. "快乐首字" is the admin setting name for that
prelude; it has nothing to do with Happy Eyeballs (RFC 6555/8305).

## What the gateway emits

The prelude is emitted only after an upstream HTTP success has opened a
Responses SSE stream. Authentication, rate-limit and other pre-stream failures
keep their original status and event shape.

- Default mode:

  ```text
  event: gateway.status
  data: {"type":"gateway.status","metadata":{"gateway_status":"upstream_connected"}}
  ```

- `.delta` compatibility mode:

  ```text
  event: gateway.status.delta
  data: {"type":"gateway.status.delta","delta":"upstream_connected","metadata":{"gateway_status":"upstream_connected"}}
  ```

The delay is a random value between the configured minimum and maximum. The
deadline is stored per request, so an account retry does not re-roll it, and
real model output arriving earlier skips the wait. The notification never
carries model text, account quota or billing data, and its bytes are excluded
from account-failover decisions.

Scope: OpenAI OAuth HTTP Responses streaming only. Chat Completions,
non-streaming requests, the native WebSocket transport and compressed requests
do not receive the prelude.

## Implementation in this build

- Setting key: `happy_first_token_settings` (JSON). The admin API is
  `GET`/`PUT /api/v1/admin/settings/happy-first-token`; the panel section is
  "快乐首字" on the Gateway tab.
- Defaults: disabled, `min_delay_ms=100`, `max_delay_ms=1000`, default event
  shape (`gateway.status`). `delta_mode` switches to `gateway.status.delta`.
- Per-group overrides keyed by the API-key group. An override replaces the
  global values completely; a nil `delta_mode` inherits the global mode.
  Overrides are validated against existing OpenAI groups on save.
- The deadline is chosen once per request and cached on the gin context, so an
  account retry does not re-roll the delay. Real upstream output arriving first
  cancels the prelude; a prelude is never inserted after the first model token.
- The prelude is emitted only after the upstream answered `200` with
  `text/event-stream`. Pre-stream 4xx/5xx keep their real status and body.
- Prelude bytes are excluded from `OpenAICompactKeepaliveAdjustedWrittenSize`,
  so pre-output failover still works after the prelude has been written.
- This site's own `first_token_ms` keeps the existing `openai_ttft_mode`
  caliber (`semantic` by default, `visible` optional). The prelude is a
  downstream compatibility signal only: it is treated like an SSE comment
  heartbeat by the in-flight usage tracker, so it neither starts our first-token
  timer nor counts as output bytes.

## How downstreams count the first token

### sub2api lineage (this repository, Wei-Shaw upstream, king/yoshub)

Two independent counters both accept the prelude:

- `backend/internal/server/middleware/usage_inflight.go` records the first
  non-heartbeat write. Only the gateway's own SSE `:` comment heartbeat is
  treated as padding, so a real `gateway.status` event counts.
- `backend/internal/service/openai_gateway_passthrough.go`
  (`openAIStreamEventIsPreamble`, `openAIStreamDataStartsSemanticTTFT`) skips
  only `response.created`, `response.queued`, `response.in_progress` and
  `response.metadata`. Every other event counts as semantic first token, and
  `gateway.status` is not on the skip list.

Result: both the default and `.delta` events are counted by the site's metric.

### new-api

- The default stream scanner (`relay/helper/stream_scanner.go`) sets
  `FirstResponseTime` on the first non-`[DONE]` `data:` frame when no predicate
  is supplied.
- The Responses paths do not supply a predicate:
  `relay/channel/openai/relay_responses.go` (Responses passthrough) and
  `relay/channel/openai/chat_via_responses.go` (chat request against a
  Responses upstream). Both count the prelude.
- The chat upstream path (`relay/channel/openai/relay-openai.go`) does supply
  `WithFirstResponsePredicate(hasOpenAIStreamOutput)`, which requires a
  `choices[]` entry with non-empty content, reasoning, tool calls and similar
  fields (`relay/channel/openai/helper.go`). That path does not count the
  prelude, but the gateway does not emit one on Chat Completions requests
  either, so the two never meet.

Conversion layers may drop unknown event types before forwarding them to the
end client. The site's own first-response timestamp is recorded in the scanner
before that conversion, so the site metric still moves.

### one-api

No first-token field exists in the analysed tree; logs carry total duration
only. There is no first-token metric to affect.

### Strict schema clients

Clients or relays that require `choices[].delta.content` or
`response.output_text.delta` treat the prelude as an unknown event and ignore
it. No safe prelude can satisfy them without inventing model output.

## Compatibility matrix

| Downstream | Channel toward this gateway | `gateway.status` | `gateway.status.delta` |
| --- | --- | --- | --- |
| sub2api lineage (king, this fork) | OpenAI Responses streaming | counted | counted |
| new-api | Responses passthrough | counted | counted |
| new-api | chat request against a Responses upstream | counted (site metric) | counted |
| new-api | Chat Completions channel | not applicable (no prelude is emitted) | not applicable |
| one-api | any | no first-token metric | no first-token metric |
| strict OpenAI-schema client | any | ignored | ignored |

## Limits

- `.delta` only helps implementations that scan for a non-empty top-level
  `delta` field. The three implementations above do not need it; the default
  event already moves their metric.
- Downstreams that speak Chat Completions to this gateway receive nothing,
  because the prelude only covers Responses streaming. A chat-shaped prelude
  carrying non-empty content would fabricate output and must not be added.
- These rows are derived from source, not from live third-party deployments.
  Forks and older releases may count differently; re-check the downstream
  version before relying on a row.

## Sources

- This repository, branch `codex/beta-smartws-operations`:
  `backend/internal/server/middleware/usage_inflight.go`,
  `backend/internal/service/openai_gateway_passthrough.go`.
- king/yoshub, branch `yoshub/production`:
  `backend/internal/service/openai_happy_first_token.go`,
  `backend/internal/service/setting_happy_first_token.go`.
- new-api (`QuantumNous/new-api`, default branch):
  `relay/helper/stream_scanner.go`,
  `relay/channel/openai/helper.go`,
  `relay/channel/openai/relay-openai.go`,
  `relay/channel/openai/relay_responses.go`,
  `relay/channel/openai/chat_via_responses.go`.
- one-api (`songquanpeng/one-api`, default branch): relay and model packages.
