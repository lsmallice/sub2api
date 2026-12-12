# Prompt audit runtime

The configured timeout of the first enabled endpoint remains the total deadline
for a synchronous evaluation. Each endpoint attempt is also bounded by its own
timeout. When fallback endpoints remain, an attempt receives no more than its
share of the remaining total budget. A slow primary therefore cannot consume
the entire budget before fallback starts. No configuration migration is needed.

The first, prioritized input chunk is evaluated before the remaining context.
If it blocks, no other chunks are sent. Otherwise, at most four remaining chunks
run concurrently. Every chunk must succeed before an allow decision; a failure,
invalid response, cancellation, or exhausted deadline never becomes an allow.
A confirmed block cancels sibling work. Planned chunk counts remain visible.

The existing global limit of 64 evaluations and per-endpoint limit of 16 calls
remain in force. New evaluations fail promptly when capacity is exhausted.
Additional chunks of an admitted evaluation wait for available endpoint capacity
within the same deadline. They do not manufacture overload events by competing
with their own siblings. Cancellation waits for started scanner calls to exit.

Asynchronous workers reload the active configuration before each queued job.
Disabling audit, reducing the worker count, or changing an endpoint therefore
takes effect even while the queue remains continuously populated. In-flight
jobs retain their captured configuration. Logs include only allowlisted endpoint
IDs, HTTP status and stable failure categories, never credentials or raw prompts.

Release acceptance must inventory every process connected to the production
audit database, including containers outside the blue/green controller. A legacy
worker sharing the database can still claim jobs after the serving slots upgrade.
Move its route and side-service dependencies to the managed pool, verify them,
then drain and gracefully stop the legacy process. Preserve failed audit evidence;
do not relabel historical failures as successful reviews.

These changes improve bounded concurrency and failover; they cannot guarantee
that arbitrary context lengths or a slow provider finish within a short deadline.
Blocking remains fail-closed. Publishing this version does not enable blocking,
change selected endpoints, expand input limits, or alter saved timeout values.

Validation covers priority ordering, complete chunk coverage, bounded fan-out,
per-node capacity, fallback after primary timeout, backup capacity while the
primary is occupied, partial failures, cancellation, block propagation, and
configuration reload between queued jobs. Run with the Go race detector.
