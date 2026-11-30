# Native AL2023 Docker trial

Use the [Docker Spot guide](../../docs/spot-docker.md) before enabling this preview
profile. No AMI or repository policy is installed by these examples.

1. Review/bake the pinned image and configure `dockerImage` privately. The Spot
   profile is `x64-docker`; trusted execution is `linux-x64` with target
   `x86_64-unknown-linux-gnu`. The repository/coordinator execution fragment is
   `routing.example.json`.
2. Opt the protected worker manifest and completion policy into
   `capabilities: ["docker-shell-v1"]` and execution contract 1. Keep all existing
   source, App and request correlation guards. Workflow inputs cannot enable it.
3. Configure `SLUICEWORK_AL2023_IMAGE` as a reviewed
   `public.ecr.aws/amazonlinux/amazonlinux@sha256:` digest for AL2023. No mutable
   image tag is accepted. Pin/verify the package inputs required by the real
   application's build as well; a digest alone does not pin later `dnf` downloads.
4. Adapt `worker.fragment.yml` into the existing authenticated worker and vendor
   the current priority adapters. Copy `bundle.example.json` to the trusted
   `.github/sluicework-bundle.json`. The fragment is not a standalone workflow.
5. The local-worker fragment first reruns the baked shared readiness probe under
   the actual rootless job identity with `no_new_privs`. It builds the generated
   scratch image from a fresh non-executable host copy, executes `/probe`, and
   checks workspace mounts, copy, credentials and metadata isolation. A successful
   build alone cannot pass this regression. Hosted fallback does not run or
   qualify this rootless check. The same full probe gates listener connection
   during bootstrap; an offline GitHub registration may already exist.
6. Run the synthetic trial: `Dockerfile` installs a compiler inside AL2023;
   `build.sh` exports the binary using `docker cp` and executes it in a fresh
   target-runtime container. Normal local workspace bind mounts are exercised.
   The same fragment selects hosted Ubuntu x86-64 for fallback.
7. In hosted completion, authenticate the selected worker, download its artifact
   ID, verify the ZIP digest, and run the unchanged native bundle/handoff verifier.
   Only then may the existing protected downstream job use the artifact. Preserve
   current-source, environment, credential and deployment concurrency gates.

Record the commit/image version, shell-mode result, output target, effective wait,
negative checks and cleanup result. Do not report job-container, service or
Docker-action compatibility based on this shell trial. No live Docker Spot or
production deployment result has been recorded for this implementation yet.
Share sanitized findings; keep account/AMI/App IDs, credentials, endpoints and
operational screenshots private.
