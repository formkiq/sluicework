# Private Actions hook lifecycle diagnostics

Actions overlay v12 adds diagnostics and the preinstalled-tools
[GitHub-dispatched smoke fixture](../examples/actions-container-spot/smoke/README.md).
The shell-only v6 image, ordinary runners, capability grants and deployment
handoff remain unchanged. Bake a fresh Actions image and use its matching
dispatcher; never patch assets in a running allocation.

## Record and privacy boundary

Each invocation attempts to write start/phase/cleanup-progress and final status into one
job-private file under `/home/runner/tmp/.sluicework-hook-diagnostics`. The directory
is `0700`, files are `0600`, and the writer retains at most 64 files of <=2 KiB.
A root supervisor scans bounded entries every two seconds, rejects symlinks,
hardlinks, foreign ownership, broad permissions and oversized/malformed files,
then copies only a valid version-2 record to its private system journal. Duplicate
keys, unknown fields and invalid enums/types are rejected, never repaired.
Diagnostic open, write, sync and close failures are best-effort: they cannot
prevent hook execution or change its result. No unsafe fallback destination is used.

The schema contains `version`, a fixed `phase`, `state`, `startedAt`, `elapsedMs`,
`operation`, `reason`, `exitCode`, `signal`, `receivedSignal` and a `cleanup` object with fixed
operation/status/reason plus exit/signal fields. Operation is a validated enum:
`none`, `pull`, `build`, `create`, `start`, `start_attach`, `inspect`,
`inspect_exit`, `exec`, `network`, `cleanup` or `write_response`. The primary
operation/result survives a cleanup failure; cleanup has its own operation and
result. The dispatcher also accepts v1 records from older allocations. Examples of phases are `prepare_job`,
`run_script_step`, `run_container_step` and `cleanup_job`. `pending`/`started`
indicates incomplete work, not success or a proven interruption cause. Cleanup
can be `not_requested`, `running`, `succeeded` or `failed`.

No raw hook input, environment, credential, error message, command argument,
response path, service log or command output is copied into these records.
Normal workflow step output keeps its existing GitHub behavior; the diagnostics
are not workflow artifacts, job summaries, public fleet health or queue receipts.
The root reader and dispatcher validate independently. Invalid/unknown versions,
fields, enum values, types, ranges and ambiguous keys are discarded. The records
are observability evidence from the job identity, not tamper-proof authentication
or a substitute for the source/artifact/deployment checks.

## VM-local default and optional console export

VM-local recording/journal collection is the default. For the next approved
private trial, explicitly set all three:

- Trusted Spot infrastructure: `"hookDiagnosticsConsole": true`.
- Optional Spot template parameter: `HookDiagnosticsConsole=true`.
- Serverless queue service template parameter: `HookDiagnosticsConsole=true`.

The infrastructure flag is snapshotted into the private allocation/launch spec
for the Actions profile only. A workflow input or environment variable cannot
enable it. The template's default-off IAM statement permits `ec2:GetConsoleOutput`
only for same-account/region instance ARNs tagged with this fleet's backend.
Instances still receive no AWS instance role. The flag/template change must be
reviewed/applied in the operator's private deployment; these source examples do
not enable a live fleet. Reset the opt-in after the trial if it is not desired.

When enabled, the root supervisor writes at most 128 validated summaries per VM
to `/dev/console` as well as the private journal. Each summary is bounded by the
fixed schema, not an arbitrary string. The dispatcher confirms fleet ownership,
requests latest EC2 console output, bounds decoded input to 128 KiB, and retains
only validated records in its existing private logs. Raw console text is never
logged. Separate private capture-status entries report empty/unavailable reads
and expiry using fixed enums/counts, not raw AWS errors. A failed dedupe
checkpoint reports `checkpoint_unavailable` rather than claiming records were
retained. Preserve appropriate access/retention controls on those dispatcher logs;
this adds no new log service, bucket, credential, public endpoint or export sink.

An opt-in allocation creates its capture receipt atomically with its existing
instance-activation write, starting in `booting`. There is no extra diagnostic
write on this activation path. The optional serverless service enables a
**keys-only** DynamoDB stream and a fleet-key-filtered mapping to the independent
collector; fleet bodies and registration credentials never enter stream events.
This wakes capture without waiting for the minute clock, including jobs that
finish between its ticks. The minute clock remains a recovery mechanism. A fleet-read failure is a separate
retry outcome, not an empty fleet: the invocation keeps retrying at two-second
intervals within its existing 45-second budget. Cancellation ends the loop; a
successful read confirming no active allocations ends it promptly. No console
request is made without a successfully loaded and validated fleet receipt.

The collector has its own concurrency reservation and 55-second Lambda timeout.
It polls in a bounded 45-second invocation while allocations are active, with
five-second per-instance read spacing and two-second loop checks. Durable claim
updates wake continuation invocations; duplicate stream notifications do not
multiply a claimed read. The always-on maintenance worker checks every two
seconds, independently of the queue tick. All optional state operations retain a
100 ms cap (and at most one tenth of the remaining caller deadline). SQLite
applies remaining deadlines to connection-local lock timeouts. Required lifecycle
writes retain their normal context and policy. Neither console reads nor failed
optional writes gate termination, runner removal or slot release.

Valid records are checkpointed/deduplicated individually before private logging,
so reordered or growing console snapshots do not repeat already-retained records.
Dedupe retains at most 128 record hashes per VM; total diagnostic metadata is
bounded to 100 KB and leaves room under the fleet receipt limit. At storage
pressure, optional capture/checkpointing is skipped. Logging remains best-effort:
a crash after checkpointing but before logging can lose a record. No exactly-once
claim is made.

Active reads do not consume the post-termination budget. Retirement requests a
prompt final read and a separate three-minute window with at most five reads,
30-second spacing and at most 64 pending captures. Each API call has a two-second
timeout and a pass has a five-second budget. Pending capture survives slot release.
Deploy the updated queue service, matching dispatcher and fresh Actions v12 image
for this trial; keep all opt-ins off in deployments that do not request export.

[AWS console output is buffered](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/troubleshoot-unreachable-instance.html#instance-console-console-output),
and latest output is supported on Nitro instances. Missing/delayed console data
or a lost final record does not establish a cause. Collect promptly around
termination and report missing evidence explicitly; do not extend VM lifetime or
block teardown for a diagnostic fetch.

## Failure and interruption semantics

Docker client results distinguish ordinary nonzero exit, received child signal,
abort, command timeout, output overflow and spawn failure. On abort/timeout the
client is reaped, with bounded TERM-to-KILL escalation, before resource cleanup.
Hook TERM/INT/HUP cancellation records the received signal separately. A primary
build/prepare failure remains the hook result when cleanup also fails; the
cleanup failure is recorded independently. A cleanup-only failure still fails.
No cleanup service output is automatically copied into diagnostics.

The supervisor retains the independent VM lifetime deadline and powers off after
listener completion. SIGKILL, abrupt Spot/host loss or unavailable storage cannot
be handled by a hook's signal handler. A started-only record distinguishes missing
completion; it cannot identify whether GitHub canceled, a process was killed, or
the VM was interrupted. Correlate private GitHub/AWS lifecycle evidence without
claiming an undetermined cause is known.

## Verification and release gate

Local suites exercise real child exit/signal/timeout/abort, original-failure
preservation despite diagnostic storage failures, strict bounded file validation,
unknown-field/credential exclusion,
console ownership, default-off snapshots, buffered retries, blocked-console
independence, slow capture persistence, real SQLite write locks, timeout isolation,
cancellation and slot release.
Run the normal Node/Go suites and `go test ./internal/awsspot` for the portable
Python collector policy test. These tests require no live AWS or Docker daemon.

A receiving trial reported real Spot placement, a private job image pull, native
execution, both Docker action types, exit-7 propagation and all three posts. A
later digest-image hook still failed after its success marker, and the collector
retained no records after termination. Merge qualification remains pending. Keep that dependency-install fixture as separate coverage.
Use the preinstalled-tools smoke to qualify actual GitHub Dockerfile main/post,
pinned image action, exit-7 propagation, final post verification, selected-worker
artifact authentication and execution of the exact verified artifact on AMD64
Spot. Record placement/image revision and positive VM/volume/runner cleanup.
Require the revised GitHub App fixture to finish successfully on actual AMD64
Spot with all three post markers. Check the retained v2 final record for the
expected failing action has `exitCode: 7`, with cleanup reported separately; an
Actions step outcome of `failure` alone does not prove the exact code. Completion
must authenticate selected worker, source revision, artifact ID, ZIP digest and
native target before executing the verified binary in a fresh pinned runtime.
After termination, confirm validated records remain in private logs and the VM,
attached volume and ephemeral registration are absent. Keep PR #6 draft until
these live outcomes are recorded.
