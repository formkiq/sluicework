# Proposed optional acknowledged hook delivery

Status: design for review only. No AWS permission, credentials, endpoint or
uploader is created by this proposal. Console export remains opt-in and
best-effort. Keep PR #6 draft until its same-run retention and cleanup gate passes.

## Why consider another delivery path

The reported v12 trial passed native Spot execution, both action types, exact
exit 7, all three posts, authenticated artifact execution and cleanup. Private
logs retained only an early prepare record. That does not identify the historical
loss stage: the terminated VM's journal evidence was not supplied.

Actions v13 adds per-record journal/serial reports, reserved final-record capacity,
bounded independent retries, and private EC2 snapshot counts/fingerprints. Use
those reports to locate the first missing stage in the next trial. A successful
socket write means local kernel acceptance, not durable EC2 console retention.
AWS documents that [console output is buffered and not continuously updated](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/troubleshoot-unreachable-instance.html#instance-console-console-output).
Faster polling or serial replay cannot provide an acknowledged delivery contract.

## Proposed path into the existing private log group

1. Add a separate trusted `hookDiagnosticsDelivery` opt-in, default disabled.
   Snapshot it at allocation acceptance. Workflow arguments cannot grant it.
2. Have the dispatcher pre-create one private stream per allocation in the
   existing private log group. Preserve its access and retention policy; do not
   delete retained records when the VM and runner are removed.
3. Deliver an allocation-scoped, short-lived STS grant to a root-only uploader.
   Its session policy allows only `logs:PutLogEvents` on that exact stream,
   with no read/list/create permissions, App key or GitHub runner credentials.
   CloudWatch supports [stream-scoped write permissions](https://docs.aws.amazon.com/service-authorization/latest/reference/list_logs.html).
   The grant must fit the worker deadline and applicable STS session-duration
   limits. Reject unsupported longer lifetimes until a refresh design is reviewed.
4. Keep the grant in root-owned memory or a mode-0600 file below a root-only
   runtime directory. Never pass it through environment/arguments, Docker mounts,
   workflow files or logs. Close grant-bearing file descriptors on exec before
   launching the listener or any job process. Preserve the no-instance-role/IMDS-denial boundary.
   Review bootstrap delivery separately: EC2 user data, if used, has control-plane
   access/retention implications that deleting a VM-local file does not erase.
5. Let the root uploader read only strictly validated v2 records and fixed delivery
   reports. Retain at most 128 records/256 KiB, reserve failure/cleanup slots and
   use bounded batches. Attach allocation ID and record fingerprint for dedupe;
   never upload raw inputs, service output, environment, console text or errors.
6. Upload proactively while the VM is running. Proposed limits: 500 ms per request,
   at most three attempts per batch and a one-second aggregate flush budget,
   clamped to remaining VM lifetime. External termination never waits for it.
   These values need qualification on a real short-job run, not assumption.
7. Use root timestamps for log event timestamps. Treat delivery as acknowledged
   only after a successful API response with no rejected events for that record;
   [PutLogEvents can return rejected-event information](https://docs.aws.amazon.com/AmazonCloudWatchLogs/latest/APIReference/API_PutLogEvents.html).
   Bound retries and dedupe replay by allocation/fingerprint. Do not gate the hook
   result, GitHub completion, termination deadline or slot release on telemetry.

This adds an AWS write-credential boundary and a new root uploader, so it requires
explicit implementation/security review before activation. A compromised root
uploader could write arbitrary messages to its granted stream until expiry;
schema validation is enforced by trusted code, not by CloudWatch IAM. Workflow
code must prove unable to access that grant, including from job/action containers.

## Required trial before merge

Run the App-dispatched native AMD64 smoke with matching reviewed assets. In the
same run, verify both Docker action types, exact exit 7, all three posts and the
authenticated artifact executed in the pinned runtime. After VM termination,
query the existing private logs for the complete v2 finished `run_container_step`
record with exit 7 and finished `cleanup_job` record. Delivery reports or aggregate
counts alone do not qualify. Confirm VM, attached volume and runner removal.

Also test rejected/expired grants, partial API rejection, network failure,
cancellation and Spot interruption. Delivery failures must stay bounded and
independent of job results and cleanup. Abrupt loss and network failure can still
lose optional records; do not claim an unconditional durability guarantee.
