# GitHub-dispatched preinstalled-tools smoke

This is separate from `../job.fragment.yml`, which retains dependency-install
coverage. A direct hook call on EC2 does not qualify this smoke: invoke its
reviewed GitHub coordinator and verify the App-selected AMD64 **Spot** worker.
Hosted fallback results must be reported separately and do not count as Spot.
No script here creates AWS resources, registers a runner, publishes an image or
changes a policy automatically.

## Prepare the pinned fixture image

On an approved native AMD64 builder, select a reviewed AL2023 **digest** as
`BASE_IMAGE` and a private registry destination as `IMAGE_TAG`. Build from this
folder using `image.Dockerfile`; its one-time package installation is outside the
smoke job. The image contains gcc/binutils, git, Node 22, curl, tar/gzip, plus the
synthetic action main/post entrypoints. Validate the architecture and tools in a
network-disabled fresh container before the operator publishes the image. Record
its registry digest, package inventory and source privately. Only an explicitly
approved registry publication should execute `docker push`.

Example approved-builder commands (run manually, not during smoke):

```bash
[[ "$BASE_IMAGE" =~ @sha256:[a-f0-9]{64}$ ]]
[[ $(uname -m) == x86_64 ]]
docker build --platform=linux/amd64 --build-arg BASE_IMAGE="$BASE_IMAGE" \
  --file image.Dockerfile --tag "$IMAGE_TAG" .
docker run --rm --network=none --entrypoint /bin/sh "$IMAGE_TAG" -c \
  'test "$(uname -m)" = x86_64; for x in gcc readelf git node curl tar gzip grep ldd uname sh; do command -v "$x" || exit 1; done'
```

Use `../prepare-smoke.mjs IMAGE@sha256:DIGEST /absolute/new/output` to render the
reviewed immutable image into the job, image action, local Dockerfile and hosted
completion fragments. It refuses mutable references and existing output paths.
Copy the rendered action/post-check folders to this same relative location in
the **private trial checkout**, commit/review them there and keep real registry
references out of public upstream examples.

## Dispatch through existing trust gates

1. Install matching Actions v12 AMI/dispatcher assets and the updated optional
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
   image references private. Confirm validated records were retained while running and remain in the
   existing private logs after termination. The dispatcher also retries buffered
   console reads best effort for three minutes; a missing final record cannot establish the cause
   of a SIGKILL, VM loss or GitHub cancellation.

Do not merge PR #6 on a direct-hook pass, hosted fallback, successful upload or
successful main steps alone. Keep dependency-install, service-health, daemon
failure, interruption/cancellation and ordinary/shell regression suites separate.
