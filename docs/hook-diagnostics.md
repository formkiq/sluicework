# Private Actions hook lifecycle diagnostics

Actions overlay v11 adds diagnostics and the preinstalled-tools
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
then copies only a valid version-1 record to its private system journal. Duplicate
keys, unknown fields and invalid enums/types are rejected, never repaired.
Diagnostic open, write, sync and close failures are best-effort: they cannot
prevent hook execution or change its result. No unsafe fallback destination is used.

The schema contains `version`, a fixed `phase`, `state`, `startedAt`, `elapsedMs`,
`reason`, `exitCode`, `signal`, `receivedSignal` and a `cleanup` object with fixed
status/reason plus exit/signal fields. Examples of phases are `prepare_job`,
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
and expiry using fixed enums/counts, not raw AWS errors. Preserve appropriate access/retention controls on those dispatcher logs;
this adds no new log service, bucket, credential, public endpoint or export sink.

Retirement and lifetime reconciliation persist a bounded capture request; they
never fetch console output. Optional capture persistence has a combined load/save
deadline of at most 100 ms and one tenth of the caller's remaining deadline.
Canceled calls skip it; failed/timed-out saves are best-effort and can lose a
capture. SQLite applies the remaining operation deadline to its connection-local
busy timeout for both reads and writes; Go cancellation alone does not bound
SQLite lock waits. Every operation sets its own timeout, retaining the normal
five-second policy for calls without a deadline. Required lifecycle writes keep
the original context. VM termination,
runner cleanup and slot release do not wait for console availability. For serverless installations, the default-off
service parameter adds a separate collector Lambda to the existing minute clock.
It has its own concurrency reservation and 15-second invocation timeout, shares
the existing private log destination, and does not load GitHub App credentials.
For always-on installations, an independent maintenance worker polls with the
process context rather than a queue tick's deadline. Deploy the updated service
as well as the matching image/dispatcher when enabling the serverless trial.

The collector retries around termination for up to three minutes (at most five
reads, 30-second minimum retry interval, at most 64 pending captures). Each read
has a 2-second timeout and a polling pass has a 5-second budget, independent of
termination. Unchanged buffered snapshots are suppressed; updated snapshots may
repeat earlier records. Logging is best-effort, not exactly once. The dispatcher
never uses diagnostic failure to reroute or fail a build.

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

The reported v9 direct-hook Docker action pass does not qualify the full GitHub
path: both dispatched trials stopped during dependency installation for an
undetermined reason. Keep that dependency-install fixture as separate coverage.
Use the preinstalled-tools smoke to qualify actual GitHub Dockerfile main/post,
pinned image action, exit-7 propagation, final post verification, selected-worker
artifact authentication and execution of the exact verified artifact on AMD64
Spot. Record placement/image revision and positive VM/volume/runner cleanup.
Keep PR #6 draft until those live outcomes are recorded.
