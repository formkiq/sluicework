# Private Actions hook lifecycle diagnostics

Actions overlay v15 adds diagnostics and the preinstalled-tools
[GitHub-dispatched smoke fixture](../examples/actions-container-spot/smoke/README.md).
The shell-only v6 image, ordinary runners, capability grants and deployment
handoff remain unchanged. Bake a fresh Actions image and use its matching
dispatcher; never patch assets in a running allocation.

## Record and privacy boundary

Each invocation attempts to write start/phase/cleanup-progress and final status into one
job-private file under `/home/runner/tmp/.sluicework-hook-diagnostics`. The directory
is `0700`, files are `0600`, and the writer retains at most 64 files of <=2 KiB.
A root supervisor scans bounded entries every half-second, rejects symlinks,
hardlinks, foreign ownership, broad permissions and oversized/malformed files,
then sends only a valid version-2 record to its private system journal. Duplicate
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

## Optional acknowledged delivery

Actions v15 adds a separate administrator-controlled, default-off root uploader
into the existing private CloudWatch log group. See the implemented
[delivery design, credential boundary and receiving-organization trial gate](hook-delivery-proposal.md).
Console export remains independent and best-effort. The receiving tester
[reports a v15 retention pass at `ba2fa07`](spot-actions-v15-qualification.md).
The first attempt's SIGTERM remains unexplained. The earlier v14 execution trial
with zero retained records did not establish its historical loss stage.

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

The VM reader reserves its 128-record budget: 32 progress records, 64 ordinary
finished records, 24 finished failures and eight finished cleanup records. It
prioritizes cleanup/failure records before ordinary records, so early progress
cannot consume the final-record allowance. Root-private pending delivery state
retries each record independently to the journal and serial device, at most
three attempts per destination. It recognizes short serial writes and retries
complete delimited frames. Only finished records are exported to serial.

Journal submission uses a separate nonblocking
[native journald socket](https://systemd.io/JOURNAL_NATIVE_PROTOCOL/), without
changing the listener's inherited stdout flags. Serial writes are nonblocking
with bounded syscall counts. Each delivery pass has a 20 ms budget clamped to
the remaining VM deadline. On normal listener exit, half of that budget is reserved for critical frames
to be replayed at the serial tail within that same budget; there is no sleep,
EC2 ACK wait or extension to VM lifetime, termination or slot release.

Each validated finished record has a canonical-JSON SHA-256 fingerprint. Fixed version-2
`Sluicework hook delivery` reports contain that fingerprint, phase, finished
state, exit code, `journal`/`serial` enums, destination attempt counts and
expected/written serial byte counts. Serial `accepted` is sticky: once a complete
write succeeds, a failed or partial shutdown replay cannot erase that history or
its successful byte counts. A separate `replay` object records `status`,
`attempts`, `expectedBytes` and `writtenBytes` for replay; `not_attempted` has zero
counts. Original and replay attempts share the existing maximum of three. If the only
serial attempt is one replay, the overall status and both byte counts must match
that replay exactly. Historical acceptance remains possible when earlier
attempts existed.
Snapshot summaries count serial history and replay outcomes separately. Counts
are report rows rather than distinct writes; legacy snapshots may retain both
an accepted report and a later failed report for the same fingerprint.

The dispatcher accepts legacy v1 reports as well. It retains an earlier accepted
report alongside a later failed legacy report, without inventing a replay label
or rewriting either attempt. Attempt counters prevent reordered older frames
from replacing newer replay evidence. Hook records remain version 2; delivery
reports have their own version. `accepted` means local kernel acceptance,
not durable journal storage or an EC2 console ACK. Reports go to the private VM
journal and, only with opt-in, serial output. Delivery-report failure cannot
replace the hook result. Confirm actual journal entries with
`journalctl _UID=0 SYSLOG_IDENTIFIER=sluicework-hooks -o cat` on the approved disposable VM while it is
still available; do not collect listener credentials or export raw console text.

The dispatcher validates records and delivery reports independently and logs
only fixed schemas in its existing private logs. Full record envelopes include
`recordId`; delivery envelopes use the same fingerprint. Snapshot summaries
include a digest of **validated content**, bounded decoded byte count, optional
EC2 update timestamp, framed/validated record counts, truncation flag, finished-failure/cleanup
counts and reported journal/serial status counts. Repeated early snapshots share
a content digest; later empty responses have zero counts and a different digest.
Counts describe the latest received snapshot, not cumulative VM totals.
No raw console output, arbitrary messages or AWS errors are retained. Delivery
reports are stage evidence, never a substitute for a complete hook record or
worker/source/artifact authentication.

Record retention and delivery-report retention checkpoint separately, so optional
stage metadata cannot block a successfully checkpointed full record. Report
retention is bounded to 256 hashes per VM; the existing 100 KB metadata/fleet
receipt safeguards remain. A failed optional checkpoint reports
`checkpoint_unavailable`. Preserve private-log access and retention controls.
This implementation adds no cloud credential, instance role, public endpoint,
bucket or log destination.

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

The snapshot parser deduplicates repeated frames and selects finished cleanup
and failure records before applying its 128-record cap. Valid records are
checkpointed/deduplicated individually before private logging,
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
Deploy the updated queue service, matching dispatcher and fresh Actions v15 image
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

The v13 source had a replay-status regression: a later partial/unavailable replay
could overwrite earlier serial acceptance. Actions v14 fixes that issue and adds
regressions for both outcomes and reordered/legacy reports.

The reported Actions v12 trial passed the GitHub-dispatched AMD64 Spot workflow,
including both Docker action types, exact exit 7, all three posts, authenticated
artifact execution and cleanup. Its private collector retained an early
`prepare_job` record but missed the finished exit-7 and cleanup records. Historical
loss cannot be localized without VM-stage evidence. Current source fixes possible
loss paths (early quota exhaustion, marking discovery as delivery, ignored short
writes and no independent retries); it does not prove the cause of that trial.

Require a fresh Actions v15 image and matching dispatcher for the next approved
App-dispatched AMD64 Spot smoke. Correlate each target finished record through
journal entry, delivery report and EC2 snapshot. After termination, query the
existing private logs for the complete v2 `run_container_step` record with
`state: finished` and `exitCode: 7`, and a complete finished `cleanup_job` record.
For acknowledged streams require `kind: hook` and the complete nested `record`;
a delivery envelope's `report.version` is not the hook record version. The separate
console collector retains its `Sluicework private hook diagnostic` prefix.
Keep the artifact handoff/native-runtime verification and positive instance,
volume and runner removal in that **same run**. Stage reports, aggregate counts
or successful workflow execution alone do not qualify merge. Keep PR #6 draft.

If the journal and serial reports show acceptance but EC2 snapshots remain stale
or empty, console delivery cannot meet the retention gate. Review the
[bounded acknowledged-delivery implementation](hook-delivery-proposal.md), which
is available in v15 and remains disabled by default. The reported `ba2fa07`
retry passed the retention gate; see the qualification record for its limits.
No polling frequency claims solve EC2's buffering contract. Keep dependency-install and other lifecycle regression
coverage separate.
