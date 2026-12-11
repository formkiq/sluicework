# Optional acknowledged private hook delivery

The [worker-lifecycle follow-up](spot-worker-lifecycle.md) adds shell delivery and
a separate lifecycle envelope with 64 reserved entries/64 KiB. The v15 findings
below remain historical evidence; current shell v9 / Actions v18 require fresh
qualification with matching dispatcher and AMIs.

Status: the receiving tester reports that the native AMD64 Actions v15 trial at
`ba2fa07` passed the final-record retention and cleanup gate. See the
[qualification record and unresolved first-attempt SIGTERM](spot-actions-v15-qualification.md).
Keep CI and final review as separate release requirements. No cloud resources or
opt-ins are activated by these source changes. VM-local recording remains the default. EC2 console export
is a separate, best-effort option; it is not an acknowledgement channel.

## Administrator setup

Use the existing private dispatcher CloudWatch log group and its existing access
and retention policy. The optional Spot template accepts
`HookDiagnosticsDelivery=true` and `HookDiagnosticsLogGroupArn=<existing ARN>`.
Use the exact group ARN without the trailing `:*`; the service template exposes
`PrivateLogGroupArn`. The template creates a writer role trusted only by the
named dispatcher role (root-path IAM role), and permits stream creation only
under `sluicework-hooks/<backend>/`. It does not create a log group, change
retention or give instances an IAM role. For a dispatcher role with an IAM path,
provide a reviewed trust policy with its exact ARN rather than the template's
root-path construction.

In protected infrastructure configuration, set `hookDiagnosticsDelivery` to an
object containing `roleArn` (the writer role output) and `logGroupArn` (that same
private group). Omitting the object disables delivery. The group and role must
belong to the configured fleet account/region; workflow inputs cannot enable it.
The default legacy AssumeRole delivery mode retains its **55 minute** limit.
The explicit [full-lifetime mode](lifecycle-delivery-long-running-workers.md)
supports 15–180 minutes with a regional, down-scoped temporary session and
versioned runtime. It is gated on fresh disposable-worker qualification; do not
shorten configured jobs to fit diagnostic credentials. Non-opted-in profiles and
their runtime limits are unchanged.

The dispatcher snapshots this configuration and creates one stream per allocation:
`sluicework-hooks/<backend>/<allocation-token>`. It requests an STS session with
only `logs:PutLogEvents` on that exact stream, with no read, list, create, GitHub,
EC2 or deployment permissions. Setup is limited to two seconds with SDK retries
disabled. A stream/grant failure leaves delivery unavailable for that allocation;
the worker can still launch. Private setup logs contain only allocation ID and
`prepared`/`unavailable`, never API responses or credentials.

## Credential and execution boundary

The grant is private bootstrap material, like the one-job JIT grant. It is saved
in protected fleet state before EC2 launch, so a lost RunInstances response or
restart reuses byte-identical user data. It is not refreshed during uncertain
launch recovery. Fleet databases therefore contain temporary secrets and need
the existing private-state access/encryption controls. Allocation receipts and
public fleet status exclude it.

EC2 user data delivers the grant into `/run/sluicework-spot/config.json`, created
with a root-only directory (`0700`) and file (`0600`). User data also remains
readable to authorized EC2 control-plane operators: deleting a VM-local file does
not erase that AWS copy. Preserve restricted user-data/state access. Nothing is
passed through the job/listener environment, arguments, workspace, artifact or
container mounts. The root supervisor uses `close_fds=True`; the uploader closes
its configuration descriptor before doing network I/O. No instance profile is
added, and existing IMDS denial remains unchanged.

The reviewed image ships the uploader; bootstrap checks its hash. A separate root
process reads only root-owned, bounded outbox files. The existing Linux identity
fixture now denies grant-file access to both listener and workflow identities;
readiness and smoke checks cover job and Docker action containers. These checks
still require the receiving organization's real Linux/Spot qualification.

## Acknowledgement, bounds and failures

The collector retains its reserved budget: 32 progress, 64 ordinary finished,
24 finished failures and eight finished cleanup records. Its root-private outbox
has at most 128 complete hook records and 128 latest delivery reports, each at
most 1 KiB. Open/write/close errors are best-effort. Both producer and uploader
validate full v2 hook schemas and fixed v2 journal/serial delivery schemas;
unknown/duplicate fields and malformed values are rejected. Raw hook input,
commands, environment, service output and transport errors are never uploaded.

Uploads contain an envelope with `allocationId`, canonical SHA-256 `recordId`,
`kind` (`hook` or `delivery`) and the complete `record` or `report`. In a hook
envelope, `recordId` fingerprints the hook record. In a delivery envelope it
fingerprints the report; `report.recordId` links back to the hook. The uploader
maintains at most 256 entries/256 KiB of message payload and deduplicates accepted
allocation/fingerprint identities in memory. It prioritizes finished failures
and cleanup, sends at most 16 events per batch, uses root timestamps and at most
three attempts per entry with bounded backoff.

A record becomes acknowledged only after HTTP 200 **and** acceptance of its index
in the response. Expired/old-event prefixes and too-new suffixes are not marked
accepted; malformed responses acknowledge nothing. Requests have a 500 ms socket
timeout. Network/DNS stalls occur in the disposable uploader process, never the
hook or dispatcher teardown. On normal shutdown or cancellation, the supervisor
allows at most one second for flushing, clamped to VM lifetime, then kills the
uploader. External Spot termination and fleet slot release never wait for it.

[PutLogEvents has no idempotency token](https://docs.aws.amazon.com/AmazonCloudWatchLogs/latest/APIReference/API_PutLogEvents.html).
A response lost after acceptance can produce a physical duplicate on retry;
consumers must deduplicate by allocation ID, kind and record fingerprint. Do not
claim exactly-once storage or unconditional durability during abrupt termination,
credential expiry or network loss. No teardown or artifact result depends on ACK.

## Receiving-organization merge gate

Bake fresh Actions v15 assets and deploy their matching reviewed dispatcher in
the private trial. Drain older experimental allocations before changing the
image pin. Preserve the existing shell v6 image and ordinary profiles. The
reviewed dispatcher now includes PR #7's run-ID persistence, strict recovery
pagination and monitoring-before-discovery fixes. PR #7 remains independently
reviewable; integrating its commits here does not merge either PR into main.
This queue-only follow-up leaves the reviewed Actions v15 VM assets unchanged. Coordinator recovery additionally
checks at most three recent unfiltered pages and five direct candidate reads
per repository per tick, retaining all normal request/check/artifact validation.

Rebuild the preinstalled smoke image from the updated action entrypoints and
retain four explicit reviewed digest pins. Correlate the allocation token in
the stream name with the private setup log or EC2 allocation tag.

Run the same GitHub App-dispatched native AMD64 Spot smoke. Verify Dockerfile and
pinned-image actions, exact exit 7, all three post steps, final worker success,
and separate authenticated artifact execution in the fresh pinned runtime.
After termination, query this allocation's stream in the existing private group.
Require complete v2 hook records with:

- `phase=run_container_step`, `state=finished`, `reason=exit`, `exitCode=7`;
- `phase=cleanup_job`, `state=finished`.

Fixed delivery reports or counts cannot substitute for those full records.
Confirm instance, encrypted root volume and ephemeral runner removal in that
same run. Exercise partial rejection, expired grants, network failure,
cancellation and simulated interruption; confirm original job results, artifact
handoff and cleanup remain independent. Leave #6 draft until this gate passes.
