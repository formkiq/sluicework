# Actions-container qualification fixtures

These are **fragments**, not standalone workflows or authorization to provision
AWS. Keep them off the initial shell-only Docker release. See
[profile configuration and limitations](../../docs/spot-actions-containers.md).

Use a private test repository's existing authenticated v3 one-job worker and
App-owned completion path. Install the reviewed container image/dispatcher and
vendor the matching adapters. Select the `x64-actions-containers` profile, grant
only each trial's capabilities in protected configuration/manifest/completion
policy, and record each accepted request's source, platform and wait privately.

1. Set `SLUICEWORK_AL2023_IMAGE` and `SLUICEWORK_DATABASE_IMAGE` to reviewed Linux
   x86-64 **digest-pinned** references in trusted repository configuration. The
   examples intentionally contain no mutable default images. For Dockerfile
   actions, replace `REVIEWED_AL2023_DIGEST` in `dockerfile-action/Dockerfile`
   before committing the fixture to the test repository's reviewed branch.
2. Integrate `job.fragment.yml` into the existing selected build job. Keep its
   request/source/build-kind guards and execution architecture check. Install
   build prerequisites, checkout the immutable source, compile the synthetic
   artifact, run dependency checks, upload the bundle, then let the existing hosted
   completion verify selected worker, ZIP digest, source and GNU x86-64 target.
   Keep the native bundle configuration from `examples/docker-spot`; add
   `completion.fragment.yml` after authenticated native handoff verification.
3. Test `service.fragment.yml` with **one** service called `database`, setting
   trusted `serviceNames: ["database"]`. Use the job-container topology first,
   then remove `container` and connect to `127.0.0.1` using the returned
   `job.services.database.ports[5432]`. Change the health command to `exit 1`
   and confirm failure **before the first step**, without a replacement build.
4. Use `actions.fragment.yml` and copy both action directories to the fixture checkout. The Dockerfile action
   exercises `INPUT_*`, entrypoint arguments, workspace writes, `GITHUB_OUTPUT`,
   logs, failure status and a post entrypoint. In `image-action/action.yml`, replace
   the pinned-image placeholder with an immutable image containing the same
   `entrypoint.sh` and `post.sh`; build/push that test image in your own registry.
   Also run a direct `docker://IMAGE@sha256:DIGEST` action. Do not treat a shell
   `docker run` as evidence that either Actions mode works.
5. Add the isolation checks in `isolation.sh` inside job and action containers,
   and the original host credential/metadata tests on the host. Try a YAML user
   mount of `/var/lib/sluicework-agent` and `options: --privileged`; both must
   fail setup clearly. Mark a file in the workspace and prove the next VM cannot
   see it. Verify no rootful socket or earlier-job state appears.
6. Repeat each successful format on hosted x86-64 by occupying the configured
   Spot slots and retaining the accepted Spot wait. Record effective wait and
   selected platform. Cancel during service preparation and a running action;
   separately break the daemon before readiness and after assignment. Simulate
   interruption through the existing dispatcher test procedure. Confirm no
   registration, VM, volume or job resource survives positive reconciliation.
7. Re-run the existing ordinary ARM64/x86-64 and shell-only Docker suites.
   Preserve their queues, artifacts and deployment gates. A verified current
   default-branch artifact may reach the existing protected hosted deploy job;
   trusted PR runs may verify but never deploy.

Run fixtures as separate accepted builds or existing mutually exclusive build
kinds. Do not turn one single-job allocation into an unauthenticated multi-job
workflow. Keep protected deployment permissions/environments separate throughout.

Share only commit/profile/mode, pass/fail per scenario and a small sanitized
reproducer. Real registry digests may be shared only when the operator intends
those images to be public. Keep raw queue records, accounts, infrastructure IDs,
App grants, credentials, operational endpoints and screenshots private.

## Short GitHub smoke with preinstalled tools

Use [smoke/README.md](smoke/README.md) to prepare a separate digest-pinned smoke
job/coordinator and post verifier. It performs no dependency installation during
the trial and verifies the full GitHub action/handoff path. Keep the original
`job.fragment.yml` package-install coverage separate. Actions v10 private hook
diagnostics and the next trial's opt-in console setup are described in
[hook-diagnostics.md](../../docs/hook-diagnostics.md).
