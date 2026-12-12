# Native listener-loss qualification

Status: **default off; live recovery gate closed**. This fixture needs separate
approval for an isolated, disposable, private test repository/fleet and bounded
cost/time limits. It deploys nothing and changes no production route, IAM policy
or retry rule. FIS remains nonqualifying: a generic client shutdown, experiment
status, exit 143 or signal alone does not establish trusted runner loss.

## Bind one synthetic request

Use the matching reviewed dispatcher and a **fresh qualification image** built
with its native v6 assets and separate `native-qualification-v1` helper:

```sh
sudo /bin/bash infrastructure/spot-native-image/bake.sh /absolute/path/to/sluicework --qualification
```

The public `native-image-assets --qualification` export is a separate one-file
bundle installed root-only outside the frozen six-file native v6 runtime. Keep
`sluicework:image-version=ubuntu24.04-native-lifecycle-v6` and additionally tag
this new AMI `sluicework:qualification-version=native-qualification-v1`. Record
the immutable AMI and both asset hashes privately. Do not retag an older image;
the dispatcher requires the extra tag before launch and verifies the helper's
root ownership, mode, regular-file identity and exact hash before starting it.
Normal native v6 images require no new asset or tag. Retain
`workerLifecycleDelivery: true`, `scoped-session-v1`, and the exact private log
destination. Select native `linux-x64` / `x64-standard` or `x64-memory` and the
existing `runnerLossRetry` policy. Use one repository and one build-only
coordinator in a separate dispatcher/backend/store, with one slot. Leave all
publication/deployment credentials and targets out of this trial.

Pause the isolated dispatcher before issuing the App coordinator request. Inspect
its authenticated request artifact to identify the exact request UUID, parent run
and immutable source/workflow revisions. In **private trusted configuration**,
add `execution.nativeQualification` only to that coordinator, for example:

```json
{
  "version": 1,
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
original attempt starts the root-only `native-qualification-v1` helper;
the durable replacement decision removes it from the replacement job. The
normal runtime assets, supervisor, deadlines and non-opted-in bootstrap bytes
are unchanged. User data carries only the helper's reviewed hash and launch
command so maximum-sized grants still fit EC2's payload limit. Its source
revision and fresh qualification AMI must match the dispatcher.
Keep the matching dispatcher until these allocations drain; older binaries do
not understand the fixture controls. Do not roll back or rewrite active records
to change a deadline, grant, helper version or armed state.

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
`oom_unknown`, `exit_evidence_unavailable`, `explicit_cancellation`,
`retry_exhausted`, `reconciliation_expired` and `retry_scheduled`. Separate fixed
provider and exit categories explain overlapping evidence without raw provider
responses or workflow output. Logs are bounded/best-effort and cannot grant a
retry or replace durable attempt history.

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
be established by a real upload response, not IAM policy simulation. In scoped
mode, GetScopedCredentials preserves the dispatcher session identity; denying
an unused legacy AssumeRole writer does not test that upload path. This is a
possible distinction to investigate, not a diagnosis of the reported trial.

The root helper probes one fixed-schema PutLogEvents event with a half-second
transport timeout. Only HTTP 403 with an allowlisted AccessDenied code yields
`delivery_denied`; expired credentials, network errors, malformed responses and
HTTP 200 partial rejection remain nonpassing, with a bounded HTTP status. It
writes only
allocation ID, timestamp, fixed status and bounded HTTP status to root-owned
`/run/sluicework-spot/native-qualification.jsonl`, then attempts the same private
stream. It never exports headers, bodies, credentials, command output or inputs.
No deny is created or removed by Sluicework.

A denied stream cannot acknowledge its own denial report. Retrieve the bounded
VM-local status using a separately approved root diagnostic channel **while the
VM is alive**, or restore the exact-stream policy within its bounded 30-second
status replay and verify the original observation in the private stream. Replay
preserves the original timestamp/result; it never reruns the denial probe or
claims acceptance of a previously rejected event. It stops when the supervisor
exits or either original deadline is reached, and teardown never waits for it.
This probe adds no SSH, instance role, public endpoint or
automatic console export. Without retained actual-response evidence, the denial
trial remains unqualified. Independently verify the authenticated GitHub result,
original shutdown deadline, runner removal and slot release. Restore the exact
policy in all cases; never grant the workflow access to the private status file.
