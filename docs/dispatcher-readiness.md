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

## Diagnose a missing build

A healthy heartbeat answers whether the dispatcher is ready. A pending
coordinator check alone says nothing about admission or capacity. Use the
[per-repository discovery mode](priority-routing.md#reliable-build-discovery)
and inspect the exact repository ID, coordinator run ID, attempt and build kind.

From the trusted operator host, with the dispatcher’s private configuration and
the same store, run this read-only inspection using synthetic example IDs.

```sh
sluicework github-queue-reconcile --config /secure/example/queue.json \
  --inspect-build 7:301:2:site
```

For Lambda also supply `--table TABLE --region REGION --app-key-secret-arn SECRET_ARN`
using the existing approved identity. Protect the resulting report as operator
data. The command compares the specific coordinator attempt, artifact,
correlated check, durable record, selected worker and App receipt. It also
lists related active requests. A stale submission title may persist until the
completion workflow finishes. Prefer the durable state, followed by authenticated
receipts. Missing evidence is inconclusive.

* Check `dispatcher_discovery` events for stage, outcome, reason, elapsed time
  and retry time. Distinguish heartbeat, parent, artifact, source, check, save
  and receipt failures. A check 404 produces `check_not_visible` and no worker.
  A delayed candidate is flagged after five minute-spaced observations. Check
  the durable row first if the scan has not yet observed a successful insert.
* Check `dispatcher_sweep` separately for lag, last complete sweep, oldest
  unresolved age and outcome or budget counts. Compare `lag_seconds` with
  `cursor_idle_seconds`. A long sweep can still advance. `stalled` means at
  least one active listing has neither advanced nor completed for five minutes.
  `count_mismatch` counts inconsistent cursor page sizes. `count_reconciled`
  counts advances after a repeated discrepancy. Check `budget_listing` for
  timeouts separately. For a `listing_timeout` event, compare `page` (the read
  that timed out) with `cursor_page` (the intended destination) in the same
  listing source. A timeout on page one or the preceding page can prevent a
  cursor read. Confirm that every enabled source progresses across ticks.
  Before enabling admission, repeat observation on a
  non-publishing canary, confirm sweep progress and provider backoff, and
  verify ordinary admission and the selected worker receipts.
  A stalled sweep can hide work
  before its first observation. Alert on missing sweep events as well. Keep
  identifiers in protected logs and use only bounded categories as metric labels.
* Compare head, tested revision, event, attempt and artifact age. A branch run
  does not close a PR check. The PR may test a synthetic merge on the same head.
  A delayed attempt may still arrive. Never deduplicate by commit alone.
* Investigate permanent rejection privately. Never edit an unrelated check.
  If a receipt exists without a queue row, stop and reconcile the original
  store and any possible workers before considering a new dispatch.

After inspecting, append `--rescan` to the same command to request discovery
of a missing current attempt. This queues only a hint under the dispatcher
lease. Normal polling revalidates everything, including current target guards.
No workflow POST, check mutation or forced result is available from this command.
The mode still controls admission. A lease conflict or mandatory provider
pause requires waiting. Neither a delay alert nor a rescan reruns a workflow.
