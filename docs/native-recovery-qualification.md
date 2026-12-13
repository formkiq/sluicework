# Reported native Spot qualification

## Listener-loss recovery at `5593a5f`

The receiving organization reported successful AMD64 Spot listener-loss recovery
at public source revision `5593a5ffb8ad610d832422c03b1315ef082d4b7f`. Accept
this evidence for that revision and scenario. **Keep the broader long-running
retry release gate closed.** This report is operator supplied, not an independent
upstream live trial or qualification of a later image.

### Scope and results

The isolated, single-slot fleet used 120-minute allocations and a bounded
five-minute replacement placement window. No deployment route was enabled.
The upstream CLI exports and installer prepared a private, encrypted Ubuntu
AMD64 image; a custom builder bootstrap was used. The full `bake.sh` wrapper was
not exercised. Deployment identities, resource IDs and operational artifact
digests remain in the operator's private qualification ledger.

- A fresh tick supplied coordinator readiness while scheduled admission stayed
  paused until the authenticated request was bound.
- The first listener-loss run had a 10-minute GitHub job timeout. It retained
  trusted `runner_lost`, signal 9 and known OOM absence, but GitHub cancelled the
  run with a timeout annotation. The cancellation veto correctly prevented
  replacement. The former `explicit_cancellation` label did not establish a user
  action.
- With a 90-minute job timeout, the listener-loss fixture produced its one-shot
  reports and authenticated loss evidence. GitHub later reported failure while
  the hold step had no conclusion. The dispatcher durably selected one retry
  and fixed its five-minute placement deadline before retirement.
- Reloading the identical dispatcher during retirement, an additional tick and
  normal ticks preserved the decision/deadline. One fresh Spot allocation began
  within the window. It kept the exact source/workflow revisions and omitted the
  qualification controls. Exactly two worker runs belonged to this request;
  both used native AMD64 Spot. There was no third worker or hosted build fallback.
- The replacement exited cleanly. Completion authenticated its selected artifact,
  verified the archive digest and executed the native binary. Coordination and
  completion themselves still used GitHub-hosted jobs.
- All four workers across the reported three runs terminated, with root volumes,
  registrations and active fleet allocations cleared. Trial repository files
  were restored and scheduling disabled.

### Limits of the listener-loss trial

The separate delivery probe retained `delivery_unavailable` with HTTP status
zero. The preserved observation arrived after a temporary stream deny ended.
This timing supports a disruption but does not identify the original HTTP
response or establish AccessDenied. That worker's artifact and cleanup passed;
**denied delivery did not qualify**. The v2 probe adds fixed diagnostic reasons,
preserves received statuses and requires an actual allowlisted denial response.

This trial qualifies a dispatcher restart **during retirement**, not uploader
restart or every restart phase. It did not simulate natural EC2 reclaim. The
earlier native long-duration and Docker evidence belongs to previous revisions.

## Denied delivery and bounded status replay at `8703d94`

**Qualified for this scenario.** On 2026-12-13 UTC the receiving organization
reported a live native AMD64 Spot pass at
`8703d94e023ba25a9f9d45142a30e15bad4c7140`. This supersedes the inconclusive
v2 delivery probe at `1ecb7f8` for denied delivery and replay only.

The receiving organization confirmed an allowlisted denial response and
retained the original observation during bounded status replay for the same
allocation. The native build passed with authenticated artifact execution,
no replacement or hosted build fallback, and confirmed worker cleanup.
The full bake wrapper remains outside this qualification.

## Additional native qualification at `4a39a0f`

On 2026-12-13 UTC the receiving organization reported three scoped passes at
`4a39a0feaa57b87fc03e0327403ca447b7c9b6c9`. The earlier listener-loss and
denied-delivery results retain their original revisions.

### Short parent session preflight — passed

With about 32 minutes remaining on the parent session, live regional STS
issued a 17-minute grant for a 15-minute worker. Grant preparation reached
the stream creation test double. For a 180-minute worker, STS rejected the
182-minute request with `InsufficientSessionLifetime`. Preparation returned
no grant and made zero stream creation attempts. The harness provisioned no
worker. Expiry during execution remains untested.

### Externally initiated uploader restart — passed

A test service stopped the original uploader, confirmed exit and restarted
the same uploader with unchanged private configuration. It signaled the
replacement uploader when the outbox sealed. The same stream received
duplicate startup records followed by listener exit, completion and poweroff.
Consumers should tolerate replayed records. This establishes recovery under
external supervision only. Automatic respawn was outside the trial.

### Bounded kernel OOM detection — passed

The kernel killed an isolated test process in a memory-limited cgroup. The
host OOM counter increased once and the lifecycle stream reported
`category=oom` and `kernelOom=true`. The listener completed successfully.
A host OOM record alone cannot identify the victim or explain a build failure.

Both worker trials used native AMD64 Spot with a 20-minute runtime and a
two-minute delivery margin. Each succeeded on one worker without replacement
or hosted build fallback. Hosted completion authenticated the selected
receipt, verified the artifact digest and executed the artifact. Both workers
terminated within their original deadlines. Worker root volumes, runner
registrations and fleet slots cleared. The test service was confined to the
disposable image. The full bake wrapper was outside scope.

## Remaining live gates

**Keep the broader release gate closed.** Exercise expiry during an active
job and verify the retry veto when a listener or build actually fails due
to OOM. The successful bounded OOM trial had no failed build to retry.
Local tests passed for known and unknown OOM evidence, but those tests
cannot establish the live failure outcome.

Repeat only in explicitly approved disposable capacity using the
[qualification guide](native-retry-qualification.md). Preserve failure,
cancellation and OOM vetoes, fixed deadlines, one replacement, authenticated
artifact handoff and positive cleanup. Automated fixtures do not establish any
of the missing live results.
