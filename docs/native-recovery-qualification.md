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

- The same allocation stream received the v2 armed baseline and the preserved
  observation. A temporary explicit deny covered the scoped issuer and only
  that stream when the helper called CloudWatch Logs `PutLogEvents`.
- The helper observed HTTP 400 with `AccessDeniedException`,
  `probeReason: access_denied` and `status: delivery_denied`. This response
  establishes the denial. After the deny expired, the stream ingested the
  status record 8.216 seconds after observation, within the 30-second bound.
  The record preserved the original timestamp and fields.
- The single worker completed within the original 120-minute allocation.
  The two-minute delivery buffer stayed fixed. Hosted completion authenticated
  the selected artifact, verified its archive digest and executed it. No
  replacement or hosted build fallback ran.
- The worker terminated, its root volume and runner registration disappeared,
  and the slot was released. The operator verified policy removal, restored
  the isolated configuration and disabled the dispatcher. Deletion of the
  detached **builder** disk was still in progress at the final check.

The fresh encrypted image used the native v6 and qualification v2 CLI exports
and upstream installer with a custom builder bootstrap. The full bake wrapper
remains untested. Keep the input hashes and resource evidence in the private
ledger.

## Remaining live gates

**Keep the broader release gate closed.** Short or expired credentials,
uploader restart and bounded live kernel OOM behavior still need separate
qualification. The replay result does not establish uploader restart recovery.

Repeat only in explicitly approved disposable capacity using the
[qualification guide](native-retry-qualification.md). Preserve failure,
cancellation and OOM vetoes, fixed deadlines, one replacement, authenticated
artifact handoff and positive cleanup. Automated fixtures do not establish any
of the missing live results.
