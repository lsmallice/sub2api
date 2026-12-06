# Preserve King request errors

Baseline: main-site production 2.4.39, commit
`e4eae5dc0a8cb86c5c4b90c04fc7c7a17d7e6373`.

The main gateway keeps deterministic Responses request failures as 400 through
HTTP JSON, SSE `error`, and SSE `response.failed`. An already-started stream
keeps its HTTP 200 transport status and carries the semantic error in its final
event. The client must not receive a second response appended to that stream.

Only provider error fields are classified. Explicit account authentication,
model availability, billing/quota, safety-policy and transient capacity signals retain their
existing behavior. This is not a blanket exception for all 400 responses and
does not change native Anthropic, Gemini or Embeddings input contracts.

Known request failures stop unchanged-request retries and account switching.
Their typed result bypasses scheduler and API-key health failure counters.
Errors preserve standard code/parameter information and existing redaction.
Terminal usage survives both SSE conversion and HTTP errors from King; the
existing `NonBillableUpstreamError` policy remains authoritative for user billing.
No new estimated usage or duplicate settlement is introduced.

## Paired acceptance

King's `TestRequestErrorContractSmartWSWire` exports 16 actual responses from a
local fake WS provider. Test this checkout with those bytes:

```sh
KING_REQUEST_ERROR_WIRE_EXPORT=/tmp/king-request-error-wire.json \
  go test -race -tags unit ./internal/service \
  -run '^TestRequestErrorContract' -count=1
```

The 16 responses are consumed in 64 combinations of streaming/non-streaming and
passthrough/normal main-gateway requests. Tests assert request-scoped errors,
correct JSON or SSE output, no failover, no health penalty, and preservation of
17 observed input / 3 observed output tokens. Other targeted tests retain the
existing 401/429/503, capacity-shed, redaction and context-window behavior.

No database migration, global timeout change or online setting change is part
of this patch. Deploy the paired King/main changes with blue/green and a bounded
observation of request attempts, semantic status, account pauses and usage.
