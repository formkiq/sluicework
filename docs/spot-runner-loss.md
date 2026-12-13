# Native memory profiles and one Spot replacement

These additions are opt-in. Existing profile defaults, fleet concurrency, ARM64
images, price ceilings, build checks and deployment handoffs remain in place.
The implementation has local automated coverage; the receiving organization's
live memory build and fault trials remain release gates.

## Select the memory route

`x64-memory` uses `m6i.large`, 2 vCPUs, 8192 MiB, with a **$0.08/hour maximum
Spot bid** (not a price quote). It shares `images.linux-x64` with `x64-standard`.
It needs no Docker image or new AMI. The approved image owner, architecture,
availability and disposable encrypted EBS-root checks still apply.
All profiles share `maxConcurrent`. The optional Spot CloudFormation template
adds only `m6i.large` to its architecture-gated instance-type allowlist.

Select it in protected `coordinators[].execution`, or as a repository execution
default. A build-kind override wins. For a **build-only** coordinator:

```json
{
  "platform": "linux-x64",
  "spotProfile": "x64-memory",
  "spotQueueMinutes": 5,
  "artifactTarget": "x86_64-unknown-linux-gnu",
  "runnerLossRetry": { "spotQueueMinutes": 5 }
}
```

Omit `runnerLossRetry` to preserve existing retry/fallback behavior. It is never
accepted from a workflow-dispatch input or uploaded request. Deployment-capable
and publication coordinators cannot opt in. Use per-coordinator settings when
the repository also publishes. The accepted policy is snapshotted, including the
replacement's 1–30 minute capacity window.

## Trusted evidence and the one-replacement limit

The dispatcher still authenticates the selected GitHub run, source, workflow,
attempt and instance. A failed step is a confirmed build failure, not runner
loss. Explicit GitHub cancellation is final. A guest poweroff, a canceled step,
or an unexplained SIGTERM alone authorizes no replacement.

A replacement requires either an authenticated EC2 Spot interruption, or a
root-observed unexpected listener exit with a known unchanged kernel OOM-kill
counter and GitHub evidence that a started step never reported completion.
Confirmed OOM or test failure vetoes replacement, including when a later reclaim
appears. Diagnostic read failures do not authorize retries. An unavailable OOM
counter cannot authorize the listener-loss path.

The durable `runnerLossRetry` decision binds the original run/VM, source and
workflow SHAs, and an absolute replacement placement deadline. It is saved
before retirement. The old registration and VM must be positively retired
before a new allocation is admitted. Both attempts remain in the App-owned queue
receipt, and each has a distinct run/request/allocation identity. Restarts and
duplicate ticks cannot create another execution or reset the deadline.

If replacement capacity cannot start, the same-architecture hosted policy is
used after the bounded capacity/startup handling and positive cleanup. Once the
replacement executes, its failure cannot trigger a third automatic execution.
A successful replacement completes the original check through the existing
authenticated artifact-verification workflow. Publication credentials and
approvals remain downstream.

## Delayed provider evidence

The original failed-run decision window remains two minutes. Opted-in builds
reserve one additional **fixed minute** for evidence, without moving that
deadline. During this grace period, a reclaim counts only when AWS supplies a
timestamp before the original deadline and after allocation creation.

The EC2 adapter reads `DescribeSpotInstanceRequests` using the request ID from
the authenticated instance. It requires the response's exact instance/request
IDs, a reclaim status (`instance-terminated-by-price` or
`instance-terminated-no-capacity`), and its `updateTime`. Guest timestamps,
unbound warnings, missing times and later reclaim times do not qualify. The
provider timestamp does not override a confirmed test/OOM failure. After grace
expires the original GitHub result is final, including across restart.

## Private native lifecycle records

Enable trusted `spot.workerLifecycleDelivery: true` and the existing
`hookDiagnosticsDelivery` destination before opting into retries. Native
CloudFormation setup also selects `WorkerLifecycleDelivery=true`,
`HookDiagnosticsDelivery=true`, the existing private log group, and its approved
`X64ImageId`. The existing Actions-image guard remains for the ordinary Actions
delivery path. Infrastructure validation still checks the selected image at
every launch.

Native supervision records bounded VM-local lifecycle data by default. Private
CloudWatch export uses the existing per-allocation stream and retention policy;
the root-only short-lived grant permits only `PutLogEvents` on that stream.
The dispatcher alone gets scoped `GetLogEvents`, never the workflow. IMDS,
bootstrap configuration and uploader state stay inaccessible to the job.
Retry-enabled native allocations use `nativeLifecycleVersion: native-lifecycle-v4`,
retaining the direct listener boundary and bounded same-VM recovery from the
standard supervisor. Ordinary routes retain v3. Native v1/v2/v3 and the earlier
PR #21 trial's integer `nativeRuntimeVersion: 1` retain their exact assets and
startup bytes across upgrade. The protected retry route adds the worker-evidence
selector; workflow inputs cannot enable it. Existing Docker-only settings do not
opt unrelated native routes into delivery.

The fixed v2 exit record contains only phase, timestamp, exit category, kernel
OOM status, and an exit code or signal. Its allocation identity and fingerprint
are in the private stream envelope. No credentials, workflow inputs or raw
command output enter it. Final records use the bounded acknowledged flush;
delivery failure cannot extend VM lifetime, change a job result or hold a slot.
An unknown kernel OOM count is recorded as unknown, not false.

Legacy acknowledged delivery retains its **55 minute** limit. The explicit
[full-lifetime mode](lifecycle-delivery-long-running-workers.md) supports the
unchanged 15–180 minute execution range with a separately bounded session. Native
assets are shipped in deterministic, bounded
cloud-init gzip user data; EC2's 16 KiB raw-payload cap remains enforced. The
shared Docker diagnostics change requires freshly baked **shell v10 / Actions
v19** images and a matching dispatcher; the native memory profile reuses the
approved Ubuntu AMD64 image. Drain old Docker allocations before changing image
pins. Qualify each new Docker image separately before enabling it.

## Receiving-organization acceptance

1. Use a private test route with the settings above, lifecycle export, and a
   30-minute runner runtime. Add `examples/native-spot/memory-build.py` to its
   existing authenticated worker. Set `SLUICEWORK_MEMORY_SMOKE=1`. It commits
   5 GiB while compiling and executing a small static AMD64 binary. Upload that
   binary with the existing source/run/target manifest and bundle adapter.
2. Confirm native `m6i.large` Spot placement, not hosted fallback. Fill the shared
   cap with mixed profiles and confirm another memory request waits. Verify the
   exact selected worker, artifact ID, ZIP digest, source and target downstream;
   execute the verified artifact in the existing pinned runtime.
3. On disposable workers, separately test a listener crash, genuine kernel OOM,
   test failure, GitHub cancellation and ambiguous guest shutdown. Only confirmed
   loss gets one fresh Spot execution. Restart the dispatcher during retirement
   and repeat ticks. Keep both attempts and the original check identity.
4. Delay observation of an AWS reclaim until just after the two-minute boundary;
   confirm only an instance-bound in-window provider timestamp qualifies within
   grace. A later reclaim must not erase an earlier test/OOM failure. Automated
   fixtures cover the timing deterministically; report actual live event times.
5. Exhaust replacement capacity and confirm its fixed deadline, same-architecture
   hosted fallback and cleanup. Fail a started replacement and confirm no third
   execution. After each run, verify removal of runner registration, VM and root
   volume, and retain only validated diagnostics in the private logs.

No commands in this guide deploy AWS, create capacity, or mutate repository
access automatically. Keep account/AMI IDs, stream names, private configuration,
raw queue records and operational logs out of public trial reports.

References: [EC2 M6i specifications](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html),
[Spot request status and timestamps](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-request-status.html),
[Spot interruption notices](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-instance-termination-notices.html),
[cloud-init gzip](https://docs.cloud-init.io/en/latest/explanation/format/gzip.html).

## Qualification status

The operator confirmed that the receiving organization's PR #21 live qualification
passed: memory-heavy AMD64 execution, one replacement, authenticated artifact
handoff, retained diagnostics and complete cleanup. The integration with current
main is revalidated with synthetic scheduler/runtime suites and hosted Linux CI.
This confirmation does not qualify the separate long-running credential change or
automatically deploy a dispatcher, image or infrastructure update.

## Long-running diagnostics follow-up

The opt-in [full-lifetime delivery mode](lifecycle-delivery-long-running-workers.md)
removes the credential-duration restriction for 15–180 minute allocations.
Native lifecycle v6 uses a reviewed native image with the same evidence supervisor
and bound uploader. Accepted v5 records keep their original inline payload.
Its qualification gate remains separate from the operator-confirmed PR #21 trial.
