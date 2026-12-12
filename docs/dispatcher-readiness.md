# Dispatcher heartbeat readiness

Workflows authenticate an App-owned heartbeat on the configured fixed commit.
Its backend binding, protocol version, readiness flag and timestamp must be
valid. The consumer expiry remains **six minutes**, with **30 seconds** of future
clock tolerance. Missing, ambiguous, malformed, stale, future-dated and explicitly
unready records fail closed. The error reports the observed age when available
and the applicable expiry/tolerance, without printing untrusted payload text.

## Refresh and scheduler ordering

The dispatcher refreshes every **two minutes**. Both the process-local cache and
cold-start reuse of an existing heartbeat use the record's publication timestamp
plus two minutes. A failed lookup or write never advances the cache deadline.
Fresh malformed/unready records are repaired, not reused. Duplicate owned checks
remain an ambiguity requiring investigation; the dispatcher does not delete or
choose among them automatically.

After acquiring the durable queue lease, the scheduler gives heartbeat updates
at most half the remaining tick, capped at **25 seconds**, before fleet
reconciliation, worker observation and terminal completion callbacks. Each
repository gets its own **five-second** limit inside that sweep. Ten cold
repositories with one-second lookups and writes need 20 seconds; rereading
fresh records cannot consume all the time needed by due records. At least half
the remaining 50-second tick stays available for queue work. Direct discovery
also bounds its heartbeat sweep to 25 seconds. Discovery does not repeat the
early attempt in the same tick. Heartbeat failures remain visible to the operator
while unrelated accepted work and completion processing continue. The original observation-before-
discovery ordering and all source, workflow, App and request checks remain.

Repositories rotate through the bounded heartbeat budget. A non-rate-limit
error for one repository does not starve other repositories. A provider quota
rejection stops further GitHub calls, retains `RetryAt` through wrapped/joined
errors, and pauses subsequent ticks in both dispatcher modes. Rate limiting may
therefore legitimately make a heartbeat stale; freshness is not extended to hide
that outage. No readiness result releases a reservation or reruns uncertain work.

## Timing hypothesis and regression evidence

The earlier implementation refreshed at five minutes and expired at six.
Minute-boundary scheduling, time spent on accepted workers/callbacks before
discovery, and API latency could exhaust the remaining minute. For example, a
record written at `00:00:59` becomes due at `00:05:59`; a `00:06:00` tick with
35 seconds of earlier work and 25 seconds of API latency can leave it stale
before publication completes. This is a reproducible timing weakness, **not a
proven diagnosis of a particular production incident**.

Deterministic tests measure actual heartbeat ages over thirty minute ticks for
nine and ten repositories, with one-second lookups/writes and both warm and
repeatedly discarded caches. The former shared five-second sweep let healthy
records exceed the six-minute expiry even though traversal eventually reached
every repository. Tests also check the two-minute refresh
and cold-reuse boundaries, fail reads/writes and recover, and verify queue-lease,
completion, authentication and backoff behavior. Consumer fixtures retain exact
six-minute and 30-second boundaries and reject wrong identities and ambiguity.
Transport fixtures verify 404/403/429 classification and secret-safe errors.

## API diagnostics and rollout

GitHub failures carry fixed operation labels and numeric HTTP status, including
404s from ordinary API calls and artifact redirects. Response bodies, headers,
credentials, signed URLs, path variables and query strings are not rendered.
Go error causes remain wrapped for `errors.Is`/`errors.As` and `RetryAt`;
JavaScript adapters preserve numeric status. Repository-specific heartbeat
context remains in the dispatcher's protected runtime logs, not heartbeat
payloads or public source fixtures.

Deploy the dispatcher update and vendor the updated Actions adapters through the
normal reviewed rollout. Old consumers keep the same expiry and remain
compatible; updated consumers provide the detailed readiness errors. No routing,
runner selection, permissions, automatic workflow rerun or deployment policy
changes are required.
