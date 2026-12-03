# GitHub-dispatched preinstalled-tools smoke

The receiving tester reports a native AMD64 Actions v15 pass at `ba2fa07`,
including both actions, all three posts, verified artifact execution, complete
final records retained after termination and cleanup. See the
[qualification record](../../../docs/spot-actions-v15-qualification.md), which
also records the unexplained first-attempt SIGTERM/exit 143. The steps below
remain the repeatable gate for subsequent runtime changes.

This is separate from `../job.fragment.yml`, which retains dependency-install
coverage. A direct hook call on EC2 does not qualify this smoke: invoke its
reviewed GitHub coordinator and verify the App-selected AMD64 **Spot** worker.
Hosted fallback results must be reported separately and do not count as Spot.
No script here creates AWS resources, registers a runner, publishes an image or
changes a policy automatically.

## Prepare the pinned fixture images

On an approved native AMD64 builder, select a reviewed AL2023 **digest** as
`BASE_IMAGE` and an explicitly approved registry destination as `IMAGE_TAG`. Build from this
folder using `image.Dockerfile`; its one-time package installation is outside the
smoke job. The image contains gcc/binutils, git, Node 22, curl, tar/gzip, plus the
synthetic action main/post entrypoints. The package list retains AL2023's
`coreutils-single` and uses `curl-minimal`, avoiding replacement-package conflicts.
Validate the architecture and tools in a network-disabled fresh container before the operator publishes the image. Record
its registry digest, package inventory and source privately. Only an explicitly
approved registry publication should execute `docker push`.

Example approved-builder commands (run manually, not during smoke):

```bash
[[ "$BASE_IMAGE" =~ @sha256:[a-f0-9]{64}$ ]]
[[ $(uname -m) == x86_64 ]]
docker build --platform=linux/amd64 --build-arg BASE_IMAGE="$BASE_IMAGE" \
  --file image.Dockerfile --tag "$IMAGE_TAG" .
docker run --platform=linux/amd64 --rm --network=none --entrypoint /bin/sh "$IMAGE_TAG" -ec \
  'test "$(uname -m)" = x86_64; uname -m; node --version; for x in gcc readelf git node curl tar gzip grep ldd uname sh; do command -v "$x" || exit 1; done'
```

Use four separately reviewed native AMD64 digest references:

| Reference | Required contents and access |
| --- | --- |
| `JOB_IMAGE` | The preinstalled-toolchain image built above; may be private. |
| `DOCKERFILE_BASE_IMAGE` | An anonymously pullable native Linux image with `/bin/sh`, `uname` and Node.js 22+ for the post script; the action copies its own main/post scripts into this base. |
| `ACTION_IMAGE` | An anonymously pullable native Linux image with `/bin/sh`, `uname`, Node.js 22+, and `/entrypoint.sh` and `/post.sh` from this fixture. The recipe above can also build this image, published only to an approved anonymous destination. |
| `RUNTIME_IMAGE` | An anonymously pullable pinned AL2023 runtime compatible with the compiled artifact. The fresh completion container executes the exact verified binary here. |

Action and runtime references may share an approved anonymous digest where their
contents meet these requirements. They must not rely on the job image's login.
The Dockerfile build path intentionally does not support private-base registry
authentication; digest-image actions and hosted completion also receive no job
pull credentials. Verify all three anonymous references from an uncredentialed
Docker configuration on the approved builder before the trial.

For a private job image, create the GitHub secrets `SMOKE_REGISTRY_USERNAME` and
`SMOKE_REGISTRY_PASSWORD` on the trusted worker repository or its existing
approved environment. Use a dedicated read-only pull credential for the job
image's registry. Do not put its value in source, command arguments, renderer
input, action build contexts or logs. The `--job-credentials` flag renders only
GitHub secret references under `jobs.build.container.credentials`; the runner's
existing temporary registry login performs the pull. Leave this flag off for an
anonymous job image.

Render the reviewed pins into a new private directory:

```bash
node ../prepare-smoke.mjs \
  --job-image "$JOB_IMAGE" \
  --dockerfile-base-image "$DOCKERFILE_BASE_IMAGE" \
  --action-image "$ACTION_IMAGE" \
  --runtime-image "$RUNTIME_IMAGE" \
  --job-credentials \
  --output "$NEW_ABSOLUTE_OUTPUT"
```

The command requires all four digest pins and refuses mutable references,
literal credential fields, unexpected flags and existing output paths. It does
not test registry reachability or publish images. Copy the rendered action and
post-check folders to the same relative location in the **private trial checkout**,
commit/review them there, and keep real registry references out of public examples.

## Dispatch through existing trust gates

1. Install matching Actions v15 AMI/dispatcher assets and the updated optional
   collector service. Keep the shell v6 image.
2. Merge `worker.fragment.yml` into the existing authenticated one-job worker;
   keep its immutable repository/workflow/request/source checks. Keep the existing
   bundle config from `examples/docker-spot/bundle.example.json` and adapters.
   The smoke steps contain no package installation or setup-node download.
3. Register `container-smoke.yml` as a separate trusted coordinator with build
   kind `container-smoke`, `deploy: false`, platform `linux-x64`, target
   `x86_64-unknown-linux-gnu`, profile `x64-actions-containers`, and modes
   `docker-job-v1,docker-action-v1` in protected configuration and the reviewed
   default-branch manifest/completion policy. The coordinator example enqueues
   through the existing App dispatcher and exits after uploading its request.
   It does not provide a new unauthenticated worker or arbitrary runner selector.
4. For the **next approved trial only**, set trusted infrastructure
   `hookDiagnosticsConsole: true` and both optional Spot and serverless queue
   service template parameters `HookDiagnosticsConsole=true`. The rendered infrastructure/stack-parameter
   fragments contain those explicit next-trial opt-ins; merge them into the
   existing private configuration rather than replacing it. All defaults remain
   off. The service opt-in installs a keys-only stream wake and independent
   active collector,
   so console reads cannot delay termination. IAM only permits
   reading instances tagged for this fleet. Revert the trial flag after evidence
   is collected; no real infrastructure setting is changed by these examples.
5. In the private trial repository, dispatch the reviewed coordinator using
   `gh workflow run container-smoke.yml --repo "$TRIAL_REPOSITORY" --ref "$REVIEWED_REF"`.
   Record the accepted request privately. Verify the receipt selected native
   AMD64 Spot and the reviewed image/profile; a ready runner label alone is not
   evidence of EC2 placement. Run only within the operator's approved cost/window.
6. Verify checkout, native build/isolation, Dockerfile main, pinned image main,
   expected exit-7 failure and their step outputs. Verify exact `exitCode: 7`
   in the retained v2 hook diagnostic; the GitHub step outcome alone is insufficient. Three post actions must write
   distinct synthetic markers. The Node post verifier is registered first, so
   it runs after their posts and fails the job if any marker is absent/duplicated.
   The bundle is written to `sluicework-smoke-bundle/`; upload must fail on zero
   files. The earlier bundle upload alone is insufficient: completion must wait for
   **final worker success after posts**, then authenticate worker/source/artifact
   ID/ZIP digest/native target and run `completion.fragment.yml` on the exact
   verified binary in a fresh pinned target-runtime container. Do not bypass the
   existing protected completion/deployment gate or add deployment credentials.
7. Verify positive runner/VM/volume cleanup externally and collect only sanitized
   lifecycle summaries. Keep raw console output, grants, account IDs and private
   image references private. Require the **complete v2** `run_container_step` record with `state: finished`
   and `exitCode: 7`, plus a complete finished `cleanup_job` record, in the private
   logs **after termination**. Correlate `recordId` with the VM journal/serial
   delivery reports and bounded EC2 snapshot counts. Reports or counts without
   the full records do not pass. In acknowledged allocation streams, match `kind: hook` and the nested `record` fields,
   not a delivery envelope's `report` fields. The separate best-effort console
   collector retains its `Sluicework private hook diagnostic` prefix. Confirm artifact handoff and resource removal
   in that same run. The dispatcher also retries buffered
   console reads best effort for three minutes; a missing final record cannot establish the cause
   of a SIGKILL, VM loss or GitHub cancellation.

Do not merge PR #6 on a direct-hook pass, hosted fallback, successful upload or
successful main steps alone. Keep dependency-install, service-health, daemon
failure, interruption/cancellation and ordinary/shell regression suites separate.

The reported v14 trial passed native execution, actions, posts, artifacts and
cleanup, but retained zero records/reports from 32 console snapshots. That does
not locate the loss stage. Use the administrator-controlled acknowledged path
in [Actions v15](../../../docs/hook-delivery-proposal.md), its matching AMI and
dispatcher, which now includes the worker-ID and strict pagination recovery
from PR #7.
Configure a runtime of at most 55 minutes and retrieve the two complete records
from that allocation's existing private CloudWatch stream after termination.
Console reports alone do not qualify. Keep #6 draft until the same-run gate passes.
