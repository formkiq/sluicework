# Native Linux Spot builds and deployment handoff

For the opt-in 8 GiB AMD64 profile and one confirmed-runner-loss replacement, see
[memory and retry setup](../../docs/spot-runner-loss.md).

Keep deployment jobs and their existing environments, OIDC roles and concurrency
controls on GitHub-hosted runners. Upgrade the dispatcher and vendored adapters
before activating this contract. These examples do not deploy infrastructure or
change any repository permissions.

The separate [native listener-loss qualification](../../docs/native-retry-qualification.md)
is a default-off, exact-request fixture for disposable recovery testing. It
requires explicit trusted configuration and a separately versioned helper image;
ordinary native profiles and workflows do not inject faults.

1. Provision the optional x86-64 image using `X64ImageId` in the reviewed Spot
   template. Pin an available Canonical or account-owned Ubuntu 24.04 **x86_64**
   EBS image and record its exact owner/root. Keep AMI/account/network values in
   private deployment configuration. Existing `ArmImageId` parameters and ARM
   profiles remain valid.
2. Set trusted dispatcher `repository.execution` defaults and optional
   `coordinators[].execution` overrides. See `routing.example.json`. A build kind
   that changes architecture must select a compatible profile and artifact target.
   Do not accept these fields from request uploads or PR inputs.
3. Add `executionContract: 1` to the default-branch `.github/sluicework.json` and
   `.github/sluicework-events.json`. List both execution platforms supported by
   the worker. Preserve the dispatcher binding and existing trust gates.
4. The worker must declare an optional `artifact_target` workflow-dispatch input
   alongside the existing `local_platform` input. For local placement use
   `[self-hosted, Linux, X64, UNIQUE_ALLOCATION_LABEL]` or its ARM64 equivalent.
   For hosted fallback map `linux-x64` to `ubuntu-24.04` and `linux-arm64` to
   `ubuntu-24.04-arm`. Never map either request to the other architecture.
5. Before compiling, run the vendored `priority/execution.mjs` with the selected
   `local_platform`. Spot also checks the native host and immutable request in
   its pre-step hook. Set `EXECUTION_PLATFORM` and `ARTIFACT_TARGET` for bundle
   creation; enable `executionContract: 1` in the bundle configuration. See
   `bundle.example.json`. Retain the repository's native artifact/runtime
   verification suite unchanged, and run it before upload and in completion.

Completion must use `resolveQueuedCompletion` to authenticate the App-selected
worker. Download **that artifact ID**, verify its ZIP digest before extraction
with `priority/artifact.mjs`, then verify the extracted bundle and its native
outputs. `verifyNativeHandoff` combines digest and bundle checks using the
receipt's source SHA, worker run ID, execution platform and artifact target.
Load bundle configuration from a reviewed trusted checkout, not from the ZIP.
The optional ELF guard checks machine type and dynamic interpreter; it does not
replace Lambda/runtime compatibility tests, dependency checks or signing.

Report the required build check only after all verifiers pass. PR results may
build and verify, but must never deploy. For default-branch deployment, recheck
the current branch SHA after any environment approval and immediately before
using the existing scoped deployment credentials. Preserve environment approvals,
OIDC subject conditions, concurrency/cancellation and immutable artifact selection.
A successful native runner is not by itself authorization to deploy.

## Receiving-organization trial

No AWS resources, App grants or existing deployments were changed while preparing
this implementation. The reported synthetic live trial below verifies the basic
x86-64 path. An existing application's native verification suite and deployment
handoff still require testing in the receiving organization's private repository
and account.
Use the full synthetic dispatcher example at
`infrastructure/priority-queue/dual-architecture.example.json` as a schema guide;
replace its fake values only in private deployment storage.

Before activation, record the existing dispatcher release/configuration, drain
in-flight work if changing registration/network scope, and review the template
change set. Add the x86-64 image/type permission without altering IAM roles used
by deployment jobs. Set a short capacity/startup window and bounded runtime for
the first canary. Enable only the intended private test repository initially.

Verify and report:

- An unchanged ARM64-only configuration and previously accepted ARM64 request
  still work after upgrade.
- A native x86-64 request gets `c6i.large`, the pinned x86-64 AMI, X64 labels and
  the official x64 runner package. The existing native artifact verifier passes
  unchanged. Confirm the recorded output target matches the deployment runtime.
- Unavailable x86-64 capacity waits until its configured deadline and uses hosted
  x86-64; free ARM64 capacity does not satisfy it.
- Wrong AMI/package/labels/host architecture fail before build steps. Wrong target
  or artifact digest fails before any deployment credentials become available.
- Mixed requests never exceed the configured reservation limit (default three). An interruption or
  ambiguous launch is reconciled before a replacement/fallback starts.
- Both the instance and runner registration disappear after success, failure and
  timeout. Confirm ephemeral disks terminate; retain no unused trial capacity.
- Only a verified current default-branch artifact reaches the existing hosted
  deploy job, with its existing approvals, credentials and concurrency controls.
  A trusted PR can build and verify but cannot deploy.

Share a minimal **sanitized** report: branch commit, OS/architecture, profile,
which checklist steps passed, and a redacted error or small reproducible fixture
for failures. Keep organization/repository inventories, account/App IDs, AMI IDs,
endpoints, keys, tokens, raw queue records and operational screenshots private.
To roll back, pause new admissions, let assigned work finish, positively clean up
allocations and registrations, then restore the recorded configuration/release.
Do not reset queue state while allocations are unconfirmed.

## Reported live trial at `0ab54b12`

The receiving operator reported the following sanitized results:

- A `c6i.large` Spot instance registered as Linux/X64, compiled a synthetic
  binary, and executed it natively.
- Hosted completion authenticated the selected worker, verified the ZIP digest
  and x86-64 target, and executed the verified binary. Local negative checks
  rejected a tampered ZIP and a mismatched target.
- With the trial's single Spot slot occupied, a second request waited and fell
  back to hosted x86-64. A two-minute capacity window resulted in dispatch after
  about three minutes, consistent with one-minute scheduler polling.
- EC2 termination and GitHub registration removal completed. The operator found
  no remaining trial instances or tagged volumes.

These are operator-reported live results with a synthetic artifact, not an
independently observed production deployment or verification of every acceptance
case. The existing application's unchanged native verification suite and hosted
deployment handoff remain outstanding. ARM64 upgrades, mixed-architecture fleet
limits and interruption recovery have automated coverage but were not included
in this live report. The queue summary now shows the accepted Spot capacity
window and deadline while waiting, rather than the primary-pool window.
