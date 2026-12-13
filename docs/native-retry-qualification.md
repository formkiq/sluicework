# Native listener-loss qualification

Status: **default off; broader release gate closed**. Native v1 listener recovery
was [reported qualified at the reviewed revision](native-recovery-qualification.md).
The receiving organization also [qualified v2 denied delivery and bounded
status replay at `8703d94`](native-recovery-qualification.md#denied-delivery-and-bounded-status-replay-at-8703d94).
Each new trial needs separate
approval for an isolated, disposable, private test repository/fleet and bounded
cost/time limits. It deploys nothing and changes no production route, IAM policy
or retry rule. FIS remains nonqualifying: a generic client shutdown, experiment
status, exit 143 or signal alone does not establish trusted runner loss.

## Bind one synthetic request

Use the matching reviewed dispatcher and a **fresh qualification image** built
with its native v6 assets and separate `native-qualification-v2` helper:

```sh
sudo /bin/bash infrastructure/spot-native-image/bake.sh /absolute/path/to/sluicework --qualification
```

The public `native-image-assets --qualification` export is a separate one-file
bundle installed root-only outside the frozen six-file native v6 runtime. Keep
`sluicework:image-version=ubuntu24.04-native-lifecycle-v6` and additionally tag
this new AMI `sluicework:qualification-version=native-qualification-v2`. Record
the immutable AMI and both asset hashes privately. Do not retag an older image;
the dispatcher requires the extra tag before launch and verifies the helper's
root ownership, mode, regular-file identity and exact hash before starting it.
Drain any older v2 qualification attempts before updating the isolated
dispatcher. Build a fresh helper image from the matching source even if the
previous test image also carried the v2 tag. The HTTP framing fix changes the
helper hash. The earlier v1 recovery evidence remains valid for that revision.
Normal native v6 images require no new asset or tag. Retain
`workerLifecycleDelivery: true`, `scoped-session-v1`, and the exact private log
destination. Select native `linux-x64` / `x64-standard` or `x64-memory` and the
existing `runnerLossRetry` policy. Use one repository and one build-only
coordinator in a separate dispatcher/backend/store, with one slot. Leave all
publication/deployment credentials and targets out of this trial.

Publish a fresh heartbeat with an isolated dispatcher tick, then pause scheduled
admission before issuing the App coordinator request. The coordinator still
requires the existing fresh heartbeat; do not bypass readiness if the six-minute
consumer window expires. Inspect
its authenticated request artifact to identify the exact request UUID, parent run
and immutable source/workflow revisions. In **private trusted configuration**,
add `execution.nativeQualification` only to that coordinator, for example:

```json
{
  "version": 2,
  "mode": "listener_loss",
  "requestId": "11111111-1111-4111-8111-111111111111",
  "parentRunId": 41,
  "sourceSha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "workflowSha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  "until": "2027-01-02T04:00:00Z",
  "afterReadySeconds": 30
}
```

Replace these synthetic values only in private storage. `until` must be after
request creation, within 24 hours of it, and permit startup plus the fixture.
It never extends a worker deadline. Resume admission only for this approved
request. A mismatched parent/request/revision, PR event, deployment, broad
multi-route configuration or unsupported profile is rejected. Do not retrofit
the fixture into existing accepted requests or edit durable queue records.

The dispatcher snapshots the controls with the request. Their digest joins the
allocation/client-token identity and allocation-scoped delivery grant. Only the
original attempt starts the root-only `native-qualification-v2` helper;
the durable replacement decision removes it from the replacement job. The
normal runtime assets, supervisor, deadlines and non-opted-in bootstrap bytes
are unchanged. User data carries only the helper's reviewed hash and launch
command so maximum-sized grants still fit EC2's payload limit. Its source
revision and fresh qualification AMI must match the dispatcher.
Keep the matching dispatcher until these allocations drain; older binaries do
not understand the fixture controls. Do not roll back or rewrite active records
to change a deadline, grant, helper version or armed state.
Already accepted v1 controls retain the exact v1 allocation token, bootstrap,
helper and version tag. Keep their original AMIs through drain. The new export
and installer produce v2 only; use control `version: 2` and a freshly baked v2
qualification image together. Do not relabel a v1 image or alter an active record.

## Worker fixture and evidence

In the existing reviewed App-selected native worker, after its normal request,
source, workflow, architecture and allocation checks, add:

```yaml
- name: Hold synthetic qualification build
  env:
    REQUEST_ID: ${{ inputs.request_id }}
    SOURCE_SHA: ${{ inputs.source_sha }}
  run: python3 examples/native-spot/qualification-ready.py
```

Copy that public helper into the trial repository at its reviewed revision.
Keep the ordinary compilation, artifact upload and hosted completion verification
after it. The helper creates a fixed marker under the reviewed native
`RUNNER_TEMP` and holds for three minutes. It exposes no credentials or controls.
The replacement runs the same workflow normally, without fault injection.

Give the GitHub job enough time to reconcile a disconnected listener. The
reported trial's 10-minute job timeout produced a timeout annotation and a
cancelled run, correctly vetoing replacement despite trusted listener-loss
evidence. Its repeat used `timeout-minutes: 90` within the unchanged 120-minute
allocation; GitHub reconciled the disconnected run after roughly nine minutes
and recovery passed. Set a reviewed timeout with room for reconciliation and
the representative build; do not shorten the allocation, extend its deadline
or infer user intent from cancellation. **Every cancellation still vetoes this
listener-loss retry**, whether user initiated, timed out or unexplained.

The root overlay validates the scoped allocation identity and accepts only a
regular, singly linked, runner-owned marker with the selected attempt and
source/workflow revisions. Symlinked path components are rejected. It requires
CloudWatch acknowledgment of its `armed` and `ready` reports, waits the bounded
10–120 second delay, and uses a pidfd to send SIGKILL to **only** its root
supervisor's one direct `Runner.Listener` child after rechecking both identities.
There are no workflow-supplied PIDs, paths or commands. Its one-shot root claim
survives duplicate helper starts. It stops after ten minutes at most, and always
before the earlier absolute fixture/allocation deadline. Parent exit, unknown
identity, missing marker, unavailable acknowledgment or missing pidfd support
prevents the fault. Diagnostic failures cannot signal a different process or
extend the original shutdown time.

The unchanged supervisor records the actual wait result and kernel OOM status.
Qualification reports themselves **never authorize retries**. The dispatcher
still needs authenticated listener-loss evidence, GitHub no-result evidence,
known OOM absence and the existing bounded reconciliation window. If GitHub
confirms a failed step or cancellation, or evidence is absent/unknown, expect
zero replacements and record an unqualified trial. Never relabel exit 143,
relax a veto, or edit a result to force qualification.

Private decision logs distinguish `confirmed_job_failure`,
`unsupported_provider_evidence`, `missing_exit_evidence`, `oom_veto`,
`oom_unknown`, `exit_evidence_unavailable`, `cancellation`,
`retry_exhausted`, `reconciliation_expired` and `retry_scheduled`. Separate fixed
provider and exit categories explain overlapping evidence without raw provider
responses or workflow output. Logs are bounded/best-effort and cannot grant a
retry or replace durable attempt history.
The neutral `cancellation` reason identifies a GitHub conclusion, not its actor.
Historical `explicit_cancellation` records are retained and are not proof of
user intent. No retry-eligibility or conclusion handling changes with this label.

## Prove one replacement and artifact

Record the exact original allocation, instance and selected run in the private
qualification ledger. Correlate the one-shot reports and original v2 listener
record with that allocation's private stream; verify the original runner and VM
retire before the replacement dispatch. Repeat scheduler ticks and restart the
dispatcher after its retry decision is durable. Require exactly one fresh Spot
instance, unchanged source/workflow SHAs, an unchanged replacement placement
deadline, both attempts in history and no third execution.

The existing completion workflow must authenticate the **selected replacement**
by exact run ID, source/workflow revisions, immutable artifact ID and ZIP digest.
Verify its native executable target and execute the authenticated bundle. Verify
VM, root-volume, registration and slot cleanup for both attempts. Hosted fallback
or a missing replacement is not a successful recovery qualification. Separately
exercise ordinary failure, explicit cancellation, kernel OOM and unavailable
delivery: each must retain its normal veto and cleanup behavior.

## Actual denied-upload probe

For a separate disposable request, select `mode: "delivery_probe"` with the same
exact bindings. It never stops a listener. Add a reviewed, bounded pause before
the marker step (within the helper's ten-minute limit) to allow the operator to
apply only an explicitly approved, temporary **exact-stream** deny to the actual
scoped session's principal before the marker is written. Scope/propagation must
be established by a real upload response, not IAM policy simulation. First retain
that allocation's `armed` record in the private stream as a baseline successful
write, and identify its actual scoped issuer session privately. Apply the
approved exact-stream deny only during the pause, then allow the marker step.
In scoped
mode, [GetScopedCredentials preserves the dispatcher session identity](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_temp_control-access_getscopedcredentials.html); denying
an unused legacy AssumeRole writer does not test that upload path. This is a
possible distinction to investigate, not a diagnosis of the reported trial.

The v2 root helper probes one fixed-schema PutLogEvents event with a half-second
transport timeout. Only a received HTTP 400 or 403 with the exact allowlisted
`AccessDenied` or `AccessDeniedException` service code yields `delivery_denied`.
Neither HTTP status alone, policy simulation nor later replay success qualifies
denial. The received numeric status (100–599) survives response-read failures;
zero means no valid HTTP status was observed. Unknown responses remain nonpassing.

V2 records add `probeReason` and `serviceCode` to the existing allocation ID,
timestamp, status and HTTP status fields:

| Probe reason | Interpretation |
| --- | --- |
| `access_denied`, `expired_credentials` | Confirmed allowlisted service error; expiry does not qualify denial |
| `timeout`, `transport_error` | Call or body-read failure; any already received HTTP status is retained |
| `incomplete_response` | Premature EOF, incomplete chunk framing or inconsistent length. Retain the numeric status if received and set the service code to `none` |
| `malformed_response` | Invalid/oversized JSON, duplicate/conflicting codes or invalid acknowledgment |
| `unexpected_http_status`, `service_error` | Non-success response, with only an allowlisted code or `unknown`/`none` |
| `partial_rejection` | HTTP 200 rejected the probe event; not an acknowledgment |
| `accepted` | HTTP 200 fully accepted the probe; not a denial |
| `unexpected_error` | An unclassified local failure; never evidence of denial |

The probe checks framing before interpreting JSON. Even a valid denial or
acknowledgment in a truncated response yields `delivery_unavailable`.
A chunked response requires an exact CRLF after each data chunk and the
final empty trailer line. A close-delimited body
may end at EOF when no length or transfer encoding was supplied. The probe
keeps its 8,192-byte body limit and 0.5-second transport timeout.

Non-probe records use `not_probed`. Error namespaces and arbitrary code text are
discarded. Only reviewed literal service-code names leave the process. Standard
CloudWatch errors can use HTTP 400, and HTTP 200 can partially reject events;
see [PutLogEvents](https://docs.aws.amazon.com/AmazonCloudWatchLogs/latest/APIReference/API_PutLogEvents.html).
The bounded v2 record is written to root-owned
`/run/sluicework-spot/native-qualification.jsonl`, then attempts the same private
stream. It never exports headers, bodies, credentials, command output or inputs.
No deny is created or removed by Sluicework.

A denied stream cannot acknowledge its own denial report. Retrieve the bounded
VM-local status using a separately approved root diagnostic channel **while the
VM is alive**, or restore the exact-stream policy within its bounded 30-second
status replay and verify the original observation in the private stream. Replay
preserves the original timestamp, HTTP status, reason and code; it never reruns the denial probe or
claims acceptance of a previously rejected event. It stops when the supervisor
exits or either original deadline is reached, and teardown never waits for it.
This probe adds no SSH, instance role, public endpoint or
automatic console export. Without retained actual-response evidence, the denial
trial remains unqualified. Independently verify the authenticated GitHub result,
original shutdown deadline, runner removal and slot release. Restore the exact
policy in all cases; never grant the workflow access to the private status file.

Count denial as qualified only after retaining a complete v2 record for the same
allocation with `status: delivery_denied`, `probeReason: access_denied`, HTTP
400/403 and the allowlisted code. The reported v1 `delivery_unavailable`/zero
response remains inconclusive, even though replay succeeded after a policy ended.
Record the actual scoped principal privately, prove the deny covered that
allocation stream at observation time, then restore the approved policy in all
cases. Verify successful artifact authentication and timely registration, VM,
volume and slot cleanup independently of whether upload was denied.
