# Docker worker lifetime and shutdown diagnosis

For ordinary `x64-standard` runners, see
[standard AMD64 lifecycle diagnostics](standard-spot-lifecycle.md). That separate
supervisor uses the same private schema and uploader with its own default-off
export setting; the Docker assets and image pins described below are unchanged.

The shared launcher for `x64-docker` and `x64-actions-containers` watches a
**listener process pidfd**, rather than setting a listener-parent `PDEATHSIG`.
Linux delivers that signal when the *spawning thread* exits, even if the listener
process remains alive. The child worker still uses `PDEATHSIG=SIGKILL` for its
single-threaded privilege-boundary parent. Explicit TERM/INT/HUP forwarding,
separate identities, anonymous IPC, no-new-privileges and one-job retirement
remain enforced. A lost listener receives a ten-second worker shutdown grace;
the root supervisor has its own bounded shutdown and independent VM deadline.
It begins `lifetime_expiring` shutdown two seconds before the maximum lifetime,
reserving time to deliver that initiating event while the uploader is alive.
The final collection/upload shares one non-renewable budget of at most one
second, shortened by the remaining VM lifetime. With private upload enabled,
the first quarter (at most 250 ms) collects late observations and performs a
last publishable drain. The root producer then atomically seals a bounded list
of the staged record fingerprints. No further records enter that snapshot.
The remaining three quarters (up to 750 ms) are reserved for the running uploader
to obtain CloudWatch acknowledgments. Its exit status is successful only when
every sealed fingerprint has been accepted, including HTTP 200 partial-rejection
handling. A failed seal, expired grant, unavailable network or timeout never
counts as acknowledgment; teardown still proceeds at the original deadline.
Observations seen after the collection cutoff remain VM-local/best-effort
console evidence, outside the acknowledged snapshot. Arbitrarily late arrival
or network failure cannot be guaranteed within a fixed shutdown deadline.
Without an uploader, local collection can use the full budget.
The hard deadline is not extended; an already-expired boot reports
`lifetime_expired` and does not launch a listener.

This addresses the thread-lifetime hypothesis; it does **not** establish the
origin of historical shutdowns. The Linux regression must reproduce thread exit
with the old setting, keep the fixed worker responsive while the listener lives,
and separately prove worker termination after actual listener exit. It runs in
the existing disposable Ubuntu credential-isolation fixture for both profiles.

## Private evidence

Both profiles write at most 64 fixed-schema v1 lifecycle records (32 KiB maximum)
to root-only `/run/sluicework-spot/lifecycle.jsonl` and best-effort private journal.
A root-only Unix datagram socket accepts only kernel-verified root credentials
from the launcher; neither the listener nor job account can submit records.
Records contain sequence, elapsed milliseconds, component, event, reason,
exit code, numeric signal and an allowlisted sender class. They exclude command
lines, environments, raw listener logs, credentials and workflow inputs.
Sequence orders **supervisor observations**, not events invisible to that VM.

VM-local remains the default. The existing administrator opt-in
`infrastructure.hookDiagnosticsDelivery` covers Actions. To also enable shell
export, explicitly set `infrastructure.workerLifecycleDelivery: true` alongside
that destination configuration. Legacy delivery retains a 55-minute limit; the
explicit [full-lifetime mode](lifecycle-delivery-long-running-workers.md) covers
the existing 15–180 minute range without changing execution deadlines. Existing global
hook-delivery settings alone do not change shell admission or its runtime.
It delivers a separate `kind: lifecycle` envelope to the allocation's existing
private CloudWatch stream, using the same root-only, short-lived, stream-scoped
`PutLogEvents` grant. Hook v2 records are unchanged. Lifecycle events have a
reserved 64-record quota, independent of hook records; validation, fingerprints,
partial rejection handling, retries and bounded shutdown flush apply to both.
No instance role, metadata access or job credential access is added. Network or
disk failure cannot decide a job result or block retirement. Delivery is bounded,
not guaranteed during abrupt power loss; missing evidence remains inconclusive.

`hookDiagnosticsConsole` remains the separate Actions-only best-effort opt-in.
It is not an acknowledged substitute for private log retention. Existing console
hook parsers do not import the additional lifecycle lines into dispatcher logs.

The dispatcher separately logs fixed-schema private control-plane events:
confirmed GitHub terminal cancellation versus completed jobs, capacity retirement,
maximum-lifetime termination, and authenticated EC2 termination observations.
Correlate by allocation ID. `job_finished` and `github_cancelled` require a
completed selected worker with its authenticated run ID and conclusion; retiring
a superseded, un-dispatched allocation is `cleanup`. `supervisor_signal` and
`listener_signal` identify observed signals without inventing their source. `listener_completed` means a
worker exit and zero listener exit, not verified workflow success. Only GitHub's
selected terminal run establishes cancellation/completion. Only EC2 Spot reason
codes establish interruption. `Client.InstanceInitiatedShutdown` means guest
poweroff; it does not identify the first signal or establish an interruption.

## Release and receiving-organization qualification

Bake **shell v10** (`ubuntu24.04-docker29.10.1-v10`) and **Actions v19**
(`ubuntu24.04-docker29.10.1-actions-v19`) with this matching dispatcher. Drain old
Docker allocations before upgrading; old AMIs have different asset hashes and
must not be retagged. Rebuild instead of reusing the earlier draft shell v8 /
Actions v17 AMIs; the supervisor asset hash has changed. Existing ordinary non-Docker profiles keep
their behavior.
Keep the rollout experimental until the following evidence is recorded privately.
The receiving organization reports three consecutive 20-minute native AMD64
builds per profile, with verified artifacts, retained private lifecycle records
and complete resource cleanup. Its report also identified the delayed EC2
interruption-reason race now addressed by the dispatcher follow-up documented
in [priority routing](priority-routing.md#delayed-ec2-interruption-reasons-after-a-failed-build).
That queue-only change does not alter the trialed VM assets. Separate cancellation,
listener-exit and expiry qualification remains governed by the checklist below.

1. On fresh native AMD64 Spot workers, run **three consecutive builds per
   profile**, each active for at least **20 minutes**. Use a representative
   dependency/compilation workload. Shell runs must build with Docker and probe
   the resulting runtime. Actions runs must compile, test and package inside the
   pinned job container. Keep tools baked into the separate smoke image as
   appropriate; a sleep-only job does not qualify the build workload.
2. For each of all six runs, authenticate Spot placement and the selected worker,
   source revision, immutable artifact ID, ZIP digest and native target in the
   existing completion workflow. Execute the verified artifact in its fresh
   pinned runtime. Preserve final worker/post-step success as the completion gate.
3. Retrieve the same allocation's private lifecycle records **after termination**;
   correlate launcher signals/exits, listener status and supervisor poweroff
   reason with GitHub and EC2. Retain full v2 failure/cleanup records for Actions.
   Verify removal of the instance, root volume and ephemeral runner registration
   and positive fleet slot release for every run. A hosted fallback does not
   count as a Spot pass. Restart the consecutive count after a failure.
4. Separately exercise GitHub cancellation, actual listener process exit and
   lifetime expiry (three additional fresh allocations). Confirm the initiating
   event, worker stop, private retained record and complete resource/slot cleanup.
   Cancellation must be authenticated from the selected GitHub run; expiry must
   retain the initial `lifetime_expiring` event while the worker is still alive,
   even when its final poweroff record loses the race with the hard deadline.
   Independently verify the dispatcher expiry decision when that path is used. Test actual listener exit in a disposable fixture;
   do not run diagnostic kill commands on a shared workstation.
5. If a signal recurs, preserve its first observation and mark its source unknown
   until evidence identifies it. Do not infer the cause from the final EC2 guest
   shutdown reason, extend the lifetime to mask it, or retry a started publisher.

References: [Linux parent-death semantics](https://man7.org/linux/man-pages/man2/PR_SET_PDEATHSIG.2const.html),
[EC2 state reasons](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_StateReason.html),
and [prior v15 qualification and its unresolved SIGTERM](spot-actions-v15-qualification.md).
