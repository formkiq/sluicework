# Full-lifetime private lifecycle delivery

Status: partial receiving-organization native and Docker qualification reported;
**long-running retry release gate closed** pending the remaining live
failure matrix.
This follow-up starts from PR #21 at `ea35001701ee58177899d115db4b76c9c0bcd5db`.
Do not enable it for production runner-loss retries until the disposable-worker
gates below pass. Nothing here deploys a dispatcher, IAM policy or AMI.

## Credential contract

The explicit `scoped-session-v1` mode covers the existing **15–180 minute** worker
runtime range. It uses regional STS
[GetScopedCredentials](https://docs.aws.amazon.com/STS/latest/APIReference/API_GetScopedCredentials.html)
to narrow the dispatcher's temporary session to `logs:PutLogEvents` on exactly
`sluicework-hooks/<backend>/<allocation>` in the configured private group.
The caller must already have that permission and enough remaining session lifetime.
The API cannot lengthen its parent session and does not accept IAM-user keys.
A denied API, insufficient parent lifetime, unsupported region, malformed grant
or invalid image/runtime pairing stops preflight before stream creation, runner
registration or EC2 launch. Original capacity/startup deadlines continue to apply;
credential failures are not confirmed worker startup failures or runner loss.

STS receives the remaining duration to the original absolute worker expiry plus
a two-minute delivery margin, rounded up to whole seconds. The session policy
also has an absolute `DateLessThan` condition at that fixed delivery deadline.
The returned expiration is checked before the stream is created (a five-second
response/clock tolerance never changes the absolute policy bound). The margin is
credential validity, not additional execution time: the existing VM shutdown,
job timeout and at-most-one-second uploader flush remain unchanged. The uploader
still stops at the worker's original lifetime and teardown never waits on AWS.

There is no refresh endpoint, refresh token or rotating worker permission. A
successful preflight grant is saved in private fleet state before registration
and reused verbatim through duplicate ticks, uncertain launch recovery and
process restarts. The binding covers allocation/backend, image ID/version,
native runtime/lifecycle version, profile and original absolute expiry. An uploader restart
revalidates that context and reads the same expiry; it cannot start another job.
An expired grant fails delivery rather than extending the job or minting credentials.
A lost STS response or failed state save may require another preflight call, but
all such grants retain the same stream and absolute authorization deadline.

## Explicit configuration

Keep the destination private and preserve its retention policy. Example trusted
infrastructure configuration:

```json
{
  "workerLifecycleDelivery": true,
  "hookDiagnosticsDelivery": {
    "credentialMode": "scoped-session-v1",
    "logGroupArn": "arn:aws:logs:us-east-1:123456789012:log-group:/example/private"
  }
}
```

Omit `roleArn` in this mode: the scoped session preserves the dispatcher's
identity instead of assuming the legacy writer role. Use a temporary execution
identity whose actual remaining lifetime covers the complete allocation plus
margin; credentials with only one hour remaining cannot admit a three-hour job.
The regional API and parent session must be qualified for the intended dispatcher
mode. Do not shorten jobs to fit a short session; renew the dispatcher identity
or correct its permitted session duration before admission.

The optional Spot template adds `HookDeliveryCredentialMode=scoped-session-v1`
alongside `HookDiagnosticsDelivery=true` and the existing log destination.
Native ARM64 retry routes use the existing required `ArmImageId` with
`WorkerLifecycleDelivery=true`; native AMD64 also supplies `X64ImageId`.
The protected retry policy selects native worker evidence. Existing
`standardLifecycleDelivery: true` routes can also select the new mode for long
standard AMD64 diagnostics without enabling runner-loss retries.
This condition alone adds backend-prefixed `logs:PutLogEvents` and
`sts:GetScopedCredentials` with an explicit 1–10,920 second request limit to the
**dispatcher**, not to any VM. The per-allocation session narrows that prefix to
one stream. The legacy writer role is retained for active legacy allocations.
No log group, instance profile, refresh service or retention change is introduced.
The parent session must have a scope-down policy layer available. Oversized
credentials or policy responses fail closed at the existing bounded-token limit;
neither is written into diagnostics.

Credentials stay in root-owned `0700` state and `0600` config, never in workflow
environments, mounts, command lines, checks or artifacts. The existing IMDS and
listener/job separation remain in force. Only existing validated hook, delivery
and lifecycle envelopes leave the VM. Missing/failed delivery is unknown evidence:
it never proves runner disappearance, absence of OOM, build success, or retry
eligibility. Existing authenticated GitHub results and artifact handoff remain
authoritative; explicit cancellation and the one-replacement limit are unchanged.

## Runtime and persisted-state compatibility

- New native allocations use `native-lifecycle-v6` and a freshly baked private
  `ubuntu24.04-native-lifecycle-v6` image. The reviewed immutable Python assets
  and job-start hook live in that image; user data carries their hashes and the
  private allocation configuration. Every asset's ownership, mode, type and hash
  is checked before listener startup. No remote runtime-code download is added.
- Native v5's inline renderer remains frozen for accepted records, including
  its size rejection. Its realistic scoped payload exceeded EC2's 16 KiB limit;
  do not reuse stock images or retag them as the image-backed revision. The
  native image path fits the synthetic 8,192-character JIT / 4,096-character
  session-token boundary as well as the original entropy fixture.
- Docker shell requires a fresh `ubuntu24.04-docker29.10.1-v11` image.
- Actions containers require a separately rebuilt
  `ubuntu24.04-docker29.10.1-actions-v20` image.
- Shell v10 and Actions v19 remain accepted for old allocations and existing
  non-opted-in routes. Their uploader asset and native v0/v1 renderings are
  frozen. Earlier shell v9 / Actions v18 and native lifecycle v1/v2/v3/v4 also
  retain their assets. Regression fingerprints cover the exact PR #21 base and
  current-main allocations.
  An old image cannot enable the new credential mode. Never retag it as v11/v20.
- The default credential mode remains legacy AssumeRole, including its 55-minute
  delivery restriction. Omitting delivery configuration changes nothing.
- Upgrade the reviewed dispatcher first while preserving active image pins and
  private fleet state. Stage new AMIs and explicitly select the new mode for new
  allocations after qualification. Active allocations keep their saved mode,
  grant, image and deadline even if current administrative settings change.
- A fleet-store schema migration is unnecessary: additions are optional private
  fields. Older binaries do not understand v2 grants or native lifecycle v5/v6;
  drain full-lifetime work before rolling back. Keep the legacy assets and IAM role through that drain.
  Do not edit active records to replace grants, extend expiry or force a retry.

## Automated validation and release gate

Automated tests use synthetic IDs/credentials, local stores and mocked STS,
CloudWatch, clocks and transports. They cover the 55/60-minute boundaries and
maximum runtime, short/expired parent sessions, malformed/overlong results,
context replay, duplicate ticks, restart recovery, legacy bootstrap bytes,
private file protection, skew, failed delivery and bounded flush. Existing
ordinary-failure/OOM/cancellation, one-replacement, queue-placement and artifact
verification suites remain required. Run the repository's Go race/vet, Node,
installer/public-source suites and security scan with a patched compiler.

**Pending external qualification.** Local implementation checks use no paid
resources. The receiving organization reported shell v11 and Actions v20 passes
at `9d4df75489bb1b738e6bf8342ad0ffc320f8241d`: 65-minute holds with 120-minute
runtimes, authenticated selected-worker artifacts, retained terminal records and
positive cleanup. Shell cancellation and deliberate exit 17 produced no
replacements. Its native attempt obtained a grant but recorded no instance ID;
the exact live rejection remains unconfirmed. The local size reproduction does
not establish that incident's cause. A queue cancellation versus failed App
check was also reported; retain both outcomes in private qualification evidence.

At `07059d04c1e01ec8d666ae921204f6cb748586e6`, the receiving organization
reported native v6 running a 65-minute AMD64 Spot build under a 120-minute
allocation. Its selected artifact authenticated, workflow access to private
files and IPv4/IPv6 metadata was denied, terminal records survived termination,
and resources were removed. The image used the upstream assets and installer;
the complete upstream bake wrapper was not exercised. Post-hour evidence came
from terminal records, not a separate intermediate heartbeat.

Native exit 17 and explicit cancellation produced zero replacements. A targeted
FIS experiment returned client-initiated shutdown and a failed GitHub step with
signal/exit-143 evidence; the existing vetoes correctly produced no replacement.
That result does not qualify natural reclaim or trusted runner-loss recovery.
Redeploying the identical dispatcher during startup establishes startup
continuity only. A simulated writer-role deny was followed by successful records;
that trial did not establish an actual denial.

At `5593a5ffb8ad610d832422c03b1315ef082d4b7f`, native listener-loss recovery
was [reported qualified](native-recovery-qualification.md): exactly one fresh
Spot replacement, immutable revisions, a fixed placement deadline through
dispatcher restart during retirement, selected-artifact execution and complete
cleanup. A separate short-timeout cancellation correctly vetoed retry. The
denial probe remained inconclusive; its zero-status observation cannot establish
the original response. The full bake wrapper was not tested.

At `8703d94e023ba25a9f9d45142a30e15bad4c7140`, the receiving organization
[qualified v2 denied delivery and bounded status replay](native-recovery-qualification.md#denied-delivery-and-bounded-status-replay-at-8703d94)
on native AMD64 Spot. This supersedes the inconclusive probe at `1ecb7f8`.

At `4a39a0f`, the receiving organization [reported three scoped passes](native-recovery-qualification.md#additional-native-qualification-at-4a39a0f)
for short-parent credential preflight, externally initiated uploader restart
and bounded kernel OOM detection. Live checks still need to verify mid-job
expiry and confirm that an OOM kill causing listener or build failure
prevents replacement. The trials did not exercise automatic respawn or
natural Spot reclamation.
Earlier native long-duration and Docker results apply to their earlier revisions
only. New helper builds require a fresh image and a separate live check.
Accepted v1 allocations keep their exact helper and bootstrap. Mock and
controlled-clock tests do not establish these live outcomes. The default-off
[native listener-loss fixture](native-retry-qualification.md)
provides a reproducible, tightly bound qualification method without broadening
eligibility or treating FIS, client shutdown or exit 143 as trusted loss.

Require explicit approval of account, region,
repository, log destination, images and cost/time limits before the following:

1. On matching fresh native and selected Docker images, run a build longer than
   one hour, with an additional maximum-runtime or controlled-clock fixture.
   Confirm the original configured job timeout and all original allocation and
   capacity/startup deadlines in the receipts.
2. Retain initial, post-one-hour and terminal private records for the same
   allocation after termination. Check the grant's exact action/stream/deadline,
   and prove listener, workflow, job container and action container identities
   cannot read its config. Confirm metadata remains inaccessible.
3. Test insufficient parent lifetime before launch and credential expiry during
   execution separately. Exercise denied delivery, cancellation and dispatcher
   and uploader restarts. Unknown delivery or OOM status alone must authorize
   zero replacements; records and cleanup must not wait for network recovery.
4. Produce trusted runner-loss evidence, verify exactly one authorized fresh
   replacement across duplicate ticks/restart, and separately retain ordinary
   test failure, an OOM-caused listener or build failure and explicit
   cancellation results without replacement.
5. Authenticate the selected replacement, source/workflow revision, artifact ID,
   digest and native target in the completion workflow; execute the verified
   artifact. Positively confirm VM, root volume, runner-registration and slot
   cleanup for both attempts, including a failed-delivery case.

Record exact source/image digests, supported credential source/region, fixed
request/allocation deadlines, redacted record identities and cleanup results.
Keep long-running retry activation and image release gates closed until this
same qualification passes. A local/mock result is not a live-delivery claim.

## Preparing the native image

On an approved clean disposable Ubuntu 24.04 builder, copy a matching native
Sluicework binary and this reviewed source. Run the recipe manually:

```sh
sudo /bin/bash infrastructure/spot-native-image/bake.sh /absolute/path/to/sluicework
```

The binary's `native-image-assets` command exports only public runtime code.
The recipe installs no credentials, worker identity or instance role. Register a
**fresh private AMI** with a single encrypted EBS root mapping, tag it
`sluicework:image-version=ubuntu24.04-native-lifecycle-v6`, and preserve its
immutable source/image evidence in private operator records. Supply that image
to the existing template's `X64ImageId` (or `ArmImageId` for a separately
qualified ARM64 bake). Set the matching trusted architecture entry, for example:

```json
{"images":{"linux-x64":{"id":"ami-00000000000000001","ownerId":"123456789012","rootDeviceName":"/dev/sda1","version":"ubuntu24.04-native-lifecycle-v6"}}}
```

Use the existing account/image IAM allowlist and scoped-session opt-ins. An old
or unversioned image is rejected before allocation/credential preparation for
new native full-lifetime work. Existing non-opted-in routes and persisted
allocations keep their saved runtimes; do not edit v5 records into v6. Retain
the old dispatcher/assets through drain and qualify the matching new dispatcher
and AMI together. This recipe and configuration example do not authorize a bake,
AWS deployment or activation.

Private dispatcher lifecycle logs now distinguish `launch_rejected` reasons
`bootstrap_size`, `bootstrap_invalid`, `image_validation`, `network_validation`,
`capacity_unavailable` and generic `launch_rejected`. These fixed codes contain
no user data, grant/JIT material or provider responses. They describe a proven
pre-launch rejection, never runner loss or permission for a replacement.
Public allocation status uses generic `launch-rejected`; actual unavailable
capacity remains `capacity-unavailable`. Existing saved end reasons are retained.
