# Standard AMD64 Spot shutdown diagnostics

New `x64-standard` allocations record the native runner supervisor's observations
before requesting poweroff. The earlier wrapper discarded `run.sh`'s return
value, and `run.sh` and `runuser` can fold the listener's original wait status.
This does not establish what initiated historical
shutdowns or change retry, placement, fleet capacity or artifact verification.

## Records and interpretation

The root supervisor writes the existing bounded lifecycle v1 schema to
`/run/sluicework-spot/lifecycle.jsonl`: at most 64 records and 32 KiB, mode 600
inside a root-only directory. Records include sequence, elapsed milliseconds,
component, event, fixed reason, exit code or observed signal, and sender class.
They exclude arguments, workflow inputs, environment variables, credentials and
raw command output. Sequence orders observations by this supervisor, not events
it could not see. Missing evidence remains unknown.

| Observation | Recorded meaning |
| --- | --- |
| Listener returns 0 | `listener_completed`; listener completion does not prove workflow success |
| Listener returns 2, 3 or 4 | Actual exit code recorded; same-VM recovery while cancellation/expiry permit |
| Listener returns another nonzero status | `unexpected_exit`, with the actual exit code |
| Listener is directly observed to exit from a signal | `unexpected_exit`, numeric signal, sender `unknown` |
| Supervisor receives TERM/INT/HUP | `supervisor_signal`; no claim about who sent it or GitHub cancellation |
| Original runtime expires | `lifetime_expired`, or `lifetime_expiring` when reserving an opt-in upload interval |
| Wrapper requests poweroff | `poweroff`, retaining the first observed stop reason |

In particular, exit code 143 stays an exit code. It is not rewritten into proof
of an external SIGTERM or AWS reclaim. An unexpected supervisor error with no
child result records `unexpected_exit` with no invented code or signal.
The v3 root supervisor starts `bin/Runner.Listener run --jitconfig ...` through
`setpriv` and a cleared environment. Both exec in place, so the supervisor waits
on the actual listener. There is no `runuser` or shell status conversion.
Exit 2 waits five seconds before relaunching. Update exits 3 and 4 wait for
`update.finished` or at most 31 seconds, matching the reviewed GitHub
wrapper. The same allocation and one-job grant are reused; no new VM, runner
registration or dispatcher attempt is created. Recovery never extends the
original lifetime and stops promptly on supervisor cancellation or expiry,
including during the update wait. It applies to AMD64 and ARM64 native runners
with or without export. Successful, signaled and other non-retryable exits do
not restart. Exit/start observations use the existing bounded journal, with
space reserved for terminal stop/poweroff evidence during repeated recovery.
UID/GID dropping, reviewed supplementary groups,
`no_new_privs`, the job-start gate and one-job registration remain enforced.
The systemd-owned VM needs no interactive PAM session. Signal sender remains
unknown even when the kernel wait status proves termination by a signal.
GitHub's authenticated selected terminal run remains authoritative for the job.
EC2 `Client.InstanceInitiatedShutdown` remains `guest_shutdown`; only confirmed
AWS Spot reason codes authorize the existing interruption fallback.
[EC2 state reasons](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_StateReason.html).

## Opt-in private retention

VM-local recording is the default. For a diagnostic trial, set
`standardLifecycleDelivery: true` in the protected dispatcher's existing `spot`
infrastructure object, alongside its reviewed `hookDiagnosticsDelivery`
destination. The existing Docker `workerLifecycleDelivery` flag does not opt
standard runners in. This new flag applies only to `x64-standard`; ARM and
Docker profiles retain their existing export settings.

### Native-only fleet example

The fleet template's `HookDiagnosticsDelivery` parameter supports native AMD64
without a Docker or Actions container image. Set these CloudFormation parameter
overrides in the private fleet deployment. Values below are synthetic: use the
approved regional Ubuntu AMD64 AMI and the exact existing private log group ARN,
without a trailing `:*`. Preserve the stack's other required parameters,
including its existing ARM image parameter and explicit network selection.

```json
[
  {"ParameterKey": "X64ImageId", "ParameterValue": "ami-00000000000000002"},
  {"ParameterKey": "DockerImageId", "ParameterValue": ""},
  {"ParameterKey": "ContainerImageId", "ParameterValue": ""},
  {"ParameterKey": "HookDiagnosticsDelivery", "ParameterValue": "true"},
  {"ParameterKey": "HookDiagnosticsLogGroupArn", "ParameterValue": "arn:aws:logs:us-east-1:123456789012:log-group:/example/private"}
]
```

Delivery requires that destination and at least one of `X64ImageId` or
`ContainerImageId`. A shell Docker image alone does not satisfy this rule.
Keeping delivery disabled preserves the existing optional-image behavior.

Add these fields to the protected dispatcher's existing `spot` object; this is
a configuration fragment, not a replacement for its image, network or fleet
settings. Use the fleet's `HookDeliveryRoleArn` output and the same log group ARN:

```json
{
  "spot": {
    "standardLifecycleDelivery": true,
    "hookDiagnosticsDelivery": {
      "roleArn": "arn:aws:iam::123456789012:role/example-hook-writer",
      "logGroupArn": "arn:aws:logs:us-east-1:123456789012:log-group:/example/private"
    }
  }
}
```

Keep the dispatcher's native `linux-x64` image mapped to that same AMI. Select
`x64-standard` for the isolated trial route with `runtimeMinutes` at most 55;
retain its existing source/workflow binding, queue policy and fleet cap. Template
acceptance does not bypass image-owner/architecture checks, profile validation
or the allocation-scoped session policy. The existing log group keeps its
retention and access controls.

### Delivery boundary

Delivery uses the existing private log group, retention and allocation-scoped
`logs:PutLogEvents` grant. No instance role or new provider permission is added.
The root-only uploader reuses the reviewed signing, validation, buffering,
partial-rejection and acknowledgment implementation. Its native adapter admits
only lifecycle records, not Actions hook files or delivery reports. It sends
while the runner executes and prioritizes stop, exit and poweroff records.
Credentials stay in root-only bootstrap configuration and never enter the job's
environment or diagnostic records. Existing metadata denial and privilege
restrictions remain enforced.

Acknowledged export requires `runtimeMinutes` at most **55**. Enabling the flag
does not block longer standard allocations: they keep VM-local recording and
their full configured runtime, request no grant, and emit the fixed private
grant status `skipped_runtime_limit`. Longer grants need a separately reviewed
renewal protocol. Export-disabled standard profiles also retain their configured
runtime. When a grant is present, shutdown starts two seconds
inside that same deadline; a hung child is stopped with one second reserved for
the existing sealed-outbox flush. No deadline is extended. The systemd unit
signals the root supervisor first (`KillMode=mixed`), allowing it to seal and
flush before systemd's bounded final group cleanup.

Full disks, rejected/expired grants, HTTP 200 partial rejection, network outages
and upload timeouts never become job results or block retirement. Grant setup
that cannot fit EC2's payload limit is reported privately and falls back to local
diagnostics; a trial must verify acknowledged delivery was actually prepared.

## Packaging and upgrade behavior

The new `native-lifecycle-v3` supervisor revision is frozen in each native
allocation before launch. Already accepted v1 and v2 allocations keep their
original supervisor and byte-identical launch payload for recovery. The v1
wrapper status cannot prove the listener's original signal or exit code; v2
lacks same-VM listener recovery. Fresh allocations receive the v3 fix.
Pre-upgrade allocations with no revision retain byte-identical legacy bootstrap
code, including during uncertain EC2 launch recovery. New native allocations
receive reviewed scripts through gzip-compressed private user data; no mutable
script download or Docker AMI is required. EC2's 16 KiB raw user-data cap and the
uploader's private configuration bound are still enforced before launch.
[cloud-init gzip support](https://docs.cloud-init.io/en/latest/explanation/format/gzip.html),
[EC2 user-data limits](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/user-data.html).

The Docker image assets, versions and readiness checks are unchanged. Existing
ordinary native workers are not upgraded or restarted in place.

## Receiving-organization qualification

Local fixtures exercise real disposable child processes and the running uploader
with synthetic CloudWatch responses. They cover clean completion, exit 143,
direct child SIGTERM with unknown sender, supervisor SIGTERM, expiry, full-disk
failures, partial rejection, expired grants and unavailable delivery. The Ubuntu
bootstrap fixture runs the rendered production launcher with real privilege
dropping and synthetic listeners that exit 143 or die from SIGTERM. It also
demonstrates that `runuser` returns 143 for both as a negative control. Poweroff
is stubbed only inside that network-isolated disposable container. This is not
live Spot qualification.

1. Use an isolated approved trial route and fresh native AMD64 Spot capacity,
   with this dispatcher revision, `x64-standard` and a 55-minute runtime. Preserve
   the repository's reviewed source/workflow binding and artifact contract.
2. Run a representative **40–50 minute build**, not a sleep-only test. Verify
   Spot placement and the selected native worker. Authenticate the uploaded
   artifact and digest in the existing completion workflow and execute its
   existing native verification suite.
3. After termination, retrieve the allocation's `kind: lifecycle` envelopes
   from the existing private stream. Check the complete listener exit/signal and
   supervisor poweroff records, their fingerprints and sequence, and correlate
   them with the selected GitHub result, allocation timestamps and EC2 reason.
   Record unknown provenance explicitly; do not infer it from guest shutdown.
4. Confirm the instance is terminated, its encrypted root volume is gone, the
   ephemeral GitHub runner is removed and the fleet slot is released.
5. Repeat with delivery unavailable. Verify retirement still meets the original
   deadline and the authenticated GitHub result remains authoritative. Exercise
   explicit cancellation and expiry separately, retaining evidence when delivery
   is healthy. Restore the isolated trial settings and verify no trial workers,
   volumes or registrations remain.

Keep all account, resource, repository, run, artifact and raw log details in the
receiving organization's private trial report. Share only sanitized qualification
results upstream. Keep production export disabled until that trial passes.

### Reported v3 trial and native-only template smoke

The receiving organization reported qualification at `d56dac8` using a temporary
fleet-template adjustment: two AMD64 Spot builds each completed 40.2 minutes of
compilation and tests. Both artifacts were authenticated by exact run ID,
digest-verified and executed. The first retained listener exit and poweroff
records. The second completed with writes denied to its allocation stream.
Cancellation and expiry also retained evidence, and all four workers, root
volumes, registrations and fleet slots were released. This does not identify
the historical shutdown trigger.

After applying the shipped native-only rule, the receiving organization should
run one short App-dispatched `x64-standard` build on fresh Spot capacity:

1. Prepare the isolated fleet stack update using the native-only overrides
   above, leaving both Docker image parameters empty. Verify the two rejection
   cases through CloudFormation stack validation using isolated, resource-free
   probe templates with the shipped parameter definitions and rules: first a
   blank destination, then a destination with both supported images blank.
   Keep fleet IAM, network and EC2 resources out of these probes, and record
   CloudFormation's rule-validation error for each invalid parameter set.
   The receiving organization observed `CREATE_COMPLETE` for both invalid
   change-set previews; preview creation does not establish rule rejection.
   After the probes, execute the valid native-only fleet update, confirm the
   writer-role output and configure its protected dispatcher destination.
2. Keep a 55-minute maximum allocation lifetime; the smoke build itself can be
   short. Verify the selected worker's EC2 Spot placement, compile/test a small
   native artifact and verify its authenticated handoff in the existing
   completion workflow.
3. After instance termination, retrieve that allocation's complete validated
   `listener`/`exited` and `supervisor`/`poweroff` lifecycle records from the
   existing private log group. Successful API calls before shutdown alone do
   not establish post-termination retention.
4. Confirm removal of the instance, root volume, ephemeral runner registration
   and fleet slot, then restore the isolated trial settings. Keep identifiers
   and raw logs in the private trial report.

The long-running trial qualifies the supervisor at the reported revision. The
short smoke separately verifies deployment through the updated, unmodified
native-only CloudFormation template before this PR leaves draft.
