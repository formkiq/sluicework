# GitHub Actions containers on Spot (experimental)

Current development images are **shell v7 / Actions v16**, pending the
[long-running shutdown qualification](spot-worker-lifecycle.md). Earlier image
revisions and live-trial reports below describe historical qualification; rebuild
both matched images for the new dispatcher and drain older Docker allocations.

This follow-up lives on `codex/actions-container-hooks`, based on the shell-Docker
trial at `a551222`. Shared identity/sudo fixes are independently available on
`codex/docker-image-identity-fix`. The shell profile retains its reviewed v6
image; this Actions overlay requires v15. The original shell-only trial branch remains unchanged.
The `x64-actions-containers` profile remains **experimental**. The receiving
tester reports a native AMD64 v15 smoke pass, including actions, posts, verified
artifact execution, retained final records and cleanup. See the
[qualification scope and unresolved first-attempt SIGTERM](spot-actions-v15-qualification.md).
Record independent results for additional modes and failure scenarios before
enabling them for production.

## Capabilities and immutable routing

The profile supports explicit opt-ins, in this canonical order:

| Capability | Experimental implementation | Qualification / remaining coverage |
| --- | --- | --- |
| `docker-job-v1` | Digest-pinned job image; shell, runner-bundled JavaScript and composite steps; workspace, environment and output files | Native AMD64 smoke and verified handoff reported passing at `ba2fa07`; qualify additional images/options separately |
| `docker-service-v1` | Service DNS on the job network; host-job loopback ports and `job.services` context; bounded health checks | Host-job loopback/database and handoff reported passing on v6/v7; job-network topology and unhealthy-service failure still pending |
| `docker-action-v1` | Digest-pinned image actions and repository Dockerfiles; inputs, arguments, output files, attached logs and exit status | Both action types, all three posts and teardown reported passing at `ba2fa07`; deliberate cancellation/interruption still separate |

All also require the existing `docker-shell-v1` isolation capability. Enable only
the selected modes in **both** the protected default-branch `.github/sluicework.json`
manifest and the trusted completion policy. Preserve execution contract 1 and
existing App/worker trust gates. In private trusted dispatcher repository defaults
or coordinator overrides, use an execution fragment such as:

```json
{
  "platform": "linux-x64",
  "spotProfile": "x64-actions-containers",
  "spotQueueMinutes": 5,
  "artifactTarget": "x86_64-unknown-linux-gnu",
  "containerCapabilities": ["docker-job-v1", "docker-service-v1", "docker-action-v1"],
  "serviceNames": ["database"]
}
```

Use the same selected list plus `docker-shell-v1` in manifest/policy `capabilities`.
Remove unneeded modes. `serviceNames` is required only for service mode: it must
list each service's YAML name **in declaration order**, matching the reviewed
worker exactly. The pinned runner omits service aliases from its hook request;
Sluicework uses this trusted snapshot for network aliases and returns service
contexts in runner order. It never guesses aliases from image names. Changing
service order/count requires reviewing the trusted configuration together.

The accepted request snapshots modes, aliases, platform, profile, target and Spot
wait. Workflow inputs/request uploads cannot grant capabilities. Generic Linux
capacity, the Mac, or another architecture cannot satisfy these requests. Spot
uses its configured capacity window; full/unavailable capacity falls back to
hosted `ubuntu-24.04` x86-64 when policy permits. All profiles share the configurable
fleet cap. A failed image/daemon preflight is startup failure: reconcile it before any
retry within the original Spot window; fall back only after that window.
A confirmed instance-side startup failure starts a persisted five-minute cooldown
for that AMI across requests and controller/Lambda restarts. Already reserved
allocations still reconcile normally; a replacement AMI has its own cooldown.
Only confirmed VM startup failures consume the per-request budget or quarantine
the image. Confirmation requires an authenticated `Client.InstanceInitiatedShutdown`
observation while the allocation is still booting, before its lifetime deadline;
the reviewed bootstrap powers off from the guest when startup fails. This
private evidence persists across controller restarts. An API-initiated
`Client.UserInitiatedShutdown` is not guest startup failure. Pre-launch
image/package unavailability, capacity rejection, AWS errors, operator shutdown,
readiness timeout alone, verified Spot interruptions and unknown termination do
not consume the budget or quarantine the image;
they may retry after reconciliation within the original window. Each request
permits at most two confirmed startup failures, then waits without new launches
until its original Spot deadline before hosted x86-64 fallback. Once assigned,
container-option, service-health or action failures fail the job without retrying
it elsewhere. Existing source, artifact digest/target and deployment gates remain.

## Separate reviewed image

On a **clean disposable Ubuntu 24.04 x86-64 builder**, run
`infrastructure/spot-docker-image/bake-actions-containers.sh`. Never run it on a
workstation or existing runner. It executes the reviewed shared v6 shell-image recipe,
then installs a separate hook overlay and static readiness fixture. Docker
29.10.1 and official checksummed runner 2.338.2 remain pinned, with runner updates
disabled. Changing assets/versions requires a new reviewed image and qualification.

The shared recipe reserves subordinate IDs exclusively for the system job
account and requires verified sudo denials for both runtime identities. It records
the qualified Ubuntu sudo package revision and startup requires that exact build.
See the [shared v6 bootstrap fix and rollout procedure](spot-docker.md#listener-parent-directory-acl-image-revision-v6).

The v5 shared parser accepts GitHub's canonical `AgentName` and explicit
`Ephemeral: "True"` grant fields, validates the exact allocation name and one-job
mode, and writes canonical settings without lowercase aliases. Credential bytes
are preserved. Synthetic wire fixtures cover false values, conflicting fields,
wrong names and unsupported files without including any real grant.

The v6 bootstrap grants only `sluicework-agent` named `r-x` access on
`/home/runner`. The pinned runner enumerates workspace parents; traversal-only
`0711` fails that check. The listener probes enumeration of every parent under
its actual identity before connection. This is not a recursive/default home ACL,
shared-group grant or permission to write the job home or read private job files.
Existing workspace/default ACLs still permit workspace management. Linux CI
reproduces the old failure, then exercises the shipped ACL helper, successful
parent enumeration, denied home writes/private-temp access and denied job access
to listener credentials under both profiles.

### Reported v6 results and v7 tool-cache fix

The v6 shell Docker trial was reported passing on native AMD64 Spot: rootless
build, uploaded-artifact verification and execution of the uploaded binary.
The v6 host-job service trial also passed on retry: PostgreSQL over loopback and
artifact handoff. GitHub canceled the first service attempt during the query;
its cause remains undetermined. These are reported external results, not new
live tests run by this source update, and do not qualify every lifecycle case.

The v6 job container failed before steps because the pinned runner translated
`/home/runner/work/_tool` to `/__w/_tool`. Its
[path translation](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Container/ContainerInfo.cs#L152-L176)
checks workspace mappings first. The v7 overlay permits that **exact** system
mount pair while retaining the existing `/__t` alias. It does not allow other
tool-cache sources/targets, user mounts onto reserved paths or symlink escapes.
Tests exercise preparation with the full runner mount list, tool-cache environment
and PATH translation, invalid pairs and duplicate targets. The actual rootless
preflight mounts `/__w/_tool` and checks a host-written tool-cache file from inside
the job container before the listener connects.

### Reported v7 progress and v8 action-input fix

The v7 tool-cache mapping passed on native AMD64 Spot: job-container initialization
and dependency installation succeeded. Checkout then failed because the hook
required shell-identifier environment names, rejecting `INPUT_PERSIST-CREDENTIALS`.
The pinned runner's
[input conversion](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/Handler.cs#L164-L175)
uppercases input IDs and replaces spaces, retaining hyphens. Docker action steps
were skipped after checkout failed, so they remain unqualified. The v7 host-job
service retry passed the PostgreSQL query and artifact handoff on Spot. Its first
attempt was canceled during `go env`; the cause remains undetermined.

The v8 overlay accepts hyphens only in uppercased `INPUT_*` keys matching documented
action input IDs. Other keys keep their existing shell-identifier restrictions;
`=`, NUL and line breaks in names are rejected. Input names/values are preserved
as separate Docker arguments without shell evaluation. Regression tests cover
checkout-style JavaScript exec, image/Dockerfile action creation, multiline and
punctuation-bearing values, malformed names and NUL values. Startup runs `env`
directly inside the job container and verifies synthetic hyphenated input values
without printing the environment. Action probes also carry those inputs.

### Reported v8 progress and v9 local Dockerfile paths

The v8 AMD64 Spot report passed checkout, the native build, PostgreSQL over the
job network and container-isolation checks. The local Dockerfile action failed in
both main and post with a workspace-path error. The pinned runner's
[local-action path handling](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/ActionManager.cs#L650-L656)
preserves `./` from the local action reference in the absolute Dockerfile path.
These reported results are not new live trials performed by this source update.

The v9 Dockerfile path handler removes **only standalone `.` components** from
an absolute path, rejects every `..` component, then applies existing workspace
containment and symlink checks and requires a regular file. It passes the validated
path to Docker's `--file` and uses its parent as build context. Main and post share
this handler; mount/state paths keep their strict canonical-spelling requirement.
Regression tests exercise the runner's `/repo/repo/./.github/actions/example/Dockerfile`
form in both phases and reject symlinked, relative, traversal and outside paths.
The actual rootless startup main/post probes also use `./` Dockerfile paths.

The separate ARM64 CI metadata-firewall fixture failed twice when Ubuntu Ports
returned package 404s. Its build now clears prior indexes, disables cached index
responses and fails on any index-update error before installing packages. Linux CI
must rerun the actual fixture; production bake/assets and isolation assertions
are not changed by this test-only refresh.

### v14 active capture, operation diagnostics and smoke handoff

The reported Actions v12 trial passed the complete GitHub-dispatched AMD64 Spot
workflow, both Docker action types, exact exit 7, all three posts, authenticated
artifact execution and cleanup. The collector retained an early prepare record
but missed the final failure/cleanup records. Merge remains blocked on retention.

Actions v14 emits strict v2 lifecycle records with primary operation/result and
independent cleanup operation/result. The dispatcher starts opt-in capture from
the active instance receipt. An optional keys-only DynamoDB stream wakes the
independent serverless collector promptly; active polling covers jobs shorter
than the minute clock interval. Transient fleet-read failures retry within the collector's existing 45-second
budget rather than ending active collection. Per-record deduplication retains validated data
in existing private logs, with a separate bounded post-termination retry. Raw
inputs/credentials never enter records or stream events. VM-local remains the
default. Actions v14 additionally reserves final-record capacity, retries local
delivery independently, detects partial serial writes and records journal/serial
stages plus received snapshot evidence. See [hook diagnostics](hook-diagnostics.md)
and the default-off [acknowledged-delivery implementation](hook-delivery-proposal.md).
The v14 overlay preserves serial acceptance across failed shutdown replay and
reports replay separately in delivery schema v2. The dispatcher retains accepted
legacy evidence and uses attempt counts to reject stale ordering; full hook
records remain v2.

The [preinstalled-tools smoke](../examples/actions-container-spot/smoke/README.md)
now bundles to a visible directory and makes an empty upload fail. Its renderer
requires separate digest pins for the job image, Dockerfile base, digest-image
action and completion runtime. Optional job credentials are fixed GitHub secret
references; action/base/runtime pulls must work anonymously and do not inherit
that login. See the smoke README for the named renderer flags and secret setup. Its earlier
upload is insufficient: final worker success, including all posts, must gate the
selected-worker/source/artifact-ID/ZIP-digest/native-target verification and
execution of the exact binary in a fresh pinned runtime. Require the expected
failure's retained diagnostic to show exact exit code 7; GitHub's step outcome
alone cannot prove it. Rebuild Actions v15 with the matching dispatcher and update
the optional collector service before the next approved App-dispatched Spot
trial. Require complete v2 finished exit-7 and cleanup_job records in private logs
after termination, plus artifact handoff and positive VM/volume/runner cleanup
in that same run before merge. Stage reports alone do not qualify. The shell v6 image remains unchanged; dependency-install fixtures remain
separate coverage.

The v4 shared probe uses `COPY --chmod=0555 probe /probe` because writing the
binary into a new build context does not preserve its executable mode. The
overlay copies this exact source to `shell-probe.py`; rebuilding only the shell
image is insufficient. Native CI builds and runs the generated scratch image
with a negative control that reproduces the plain-COPY execution failure. The
actual rootless job-identity probe still gates listener connection, and the live
shell worker reruns it before AL2023 build/handoff. Hosted or diagnostic-VM success
does not replace full ephemeral Spot qualification of each profile.

The reported v2 AMD64 Spot trial stopped in the shared bootstrap before any
container hooks ran: the clean daemon PATH omitted `sysctl`, then a diagnostic
VM exposed implicit systemd cgroup selection without a user slice. Hosted
fallback/handoff and cleanup passed in that earlier report. The later v6 results
above supersede its shell/host-service blockers; remaining modes still need tests.
The v6 image retains the system `sbin`
PATH, explicit manually supervised rootless mode (`CgroupDriver=none` on v2
cgroups), bounded readiness retry and private/redacted startup diagnostics.
It does not enable a user service manager or change credential/metadata isolation.

Bake a fresh stock Ubuntu AMD64 Actions v15 image with its matching dispatcher,
retaining the unchanged shell v6 recipe/image. With the shell trial reported
passing, retest job containers, job-network services and Docker actions; recheck
host services for regression. The actual job-identity scratch container and
tool-cache, hyphenated-input and local Dockerfile main/post probes must succeed
before the listener connects. Record
cgroup/storage diagnostics, selected worker, source/digest/target handoff and
positive VM/volume/registration cleanup. Hosted fallback does not qualify Spot.
Do not retrofit v15 overlay files into an existing allocation. Rebuild the AMI and
deploy its matching dispatcher/configuration together; pause Actions admission
and positively reconcile unstarted older Actions allocations first. Ordinary
and shell-only image requirements remain unchanged.

Bake an account-owned AMI with only its disposable EBS root, tag it
`sluicework:image-version=ubuntu24.04-docker29.10.1-actions-v15`, and configure
`ContainerImageId` in the reviewed optional Spot template. This scopes launch
permission to that exact additional image and the existing `c6i.large` type.
Keep AMI/network/account values in private deployment configuration. Add the
following infrastructure fragment there, retaining existing native/shell images:

```json
{
  "containerImage": {
    "id": "ami-00000000000000004",
    "ownerId": "123456789012",
    "rootDeviceName": "/dev/sda1",
    "version": "ubuntu24.04-docker29.10.1-actions-v15"
  },
  "volumeGiB": 32
}
```

The dispatcher validates AMI ownership, availability, architecture, root and
version before launch. Boot verifies overlay hashes and helper/probe integrity.
The job UID under `no_new_privs` runs the original credential/metadata/isolation
probes, then an offline scratch fixture through the selected hooks: the full
runner mount list and job scripts, service networking/health, host loopback ports,
and image/Dockerfile main/post actions as applicable. Diagnostics record profile, modes and versions. Offline JIT
registration may exist while provisioning; **the listener connects and accepts
work only after readiness succeeds**. This ordering is intentional.

## Supported hook/options subset

The implementation handles `prepare_job`, `run_script_step`,
`run_container_step` and `cleanup_job` using the pinned runner's protocol.
It accepts the runner's `container` field, ordered service array and string-array
port mappings; `jobContainer` is also accepted for the documented shape. Ambiguous
duplicate job fields fail. Response service contexts use the runner's ordered list.

- Images must contain `@sha256:` followed by a full digest and inspect as Linux
  `amd64`. No emulation or substitution. Dockerfile actions use a real regular
  Dockerfile inside the checked-out workspace/actions directory and that file's
  directory as build context. Only standalone `.` components in an absolute
  Dockerfile path are removed before validation; `..` and symlinked/outside paths
  are rejected. This exception does not apply to mounts. Pin reviewed base images.
- Job images need `/bin/sh`, `sleep`, and the libraries required by the runner's
  bundled JavaScript runtime. Alpine detection is returned, but Alpine/musl and
  ARM64 are **not qualified**. Nested Docker inside a job/action is unsupported;
  neither Docker socket is mounted into these containers.
- Required runner mounts include workspace/actions/temp/tool directories,
  read-only externals, GitHub home/workflow/file-command state and action temp.
  Tool cache accepts only the fixed workspace `_tool` source at `/__w/_tool`
  (the pinned runner mapping) or the retained `/__t` alias.
  Missing allowlisted runner directories (including `_actions` for shell-only
  jobs) are created under the verified workspace; arbitrary user paths and
  externals are never created, and symlinks/files are rejected there.
  The automatically supplied rootful-socket mount is omitted. Explicit user
  mounts must be real absolute workspace binds to nonreserved container paths.
  Symlinks, YAML named/anonymous-volume requests and arbitrary host mounts are
  rejected. Image-declared disposable volumes remain in the bounded daemon store
  and are removed with their containers.
- Health options: `--health-cmd`, `--health-interval`, `--health-timeout`,
  `--health-start-period` (1–60 seconds), `--health-retries` (1–30). A 180-second
  overall readiness deadline also bounds image-defined health checks. Services
  without health checks are ready when running; configure a database health check.
  Other create options are rejected, including privileged/devices/capability flags,
  host namespaces/networking, custom mounts and unqualified cgroup limits.
- Host services accept container ports or `host:container[/tcp|/udp]` entries;
  published ports always bind `127.0.0.1`, never all interfaces. Use unprivileged
  host ports or dynamic assignment. Job-container services communicate by their
  trusted names on the private per-job bridge; no host port is published there.
- Registry authentication accepts only the matching registry hostname. An empty
  name from the pinned runner is normalized to Docker Hub only for Docker Hub
  image references; explicit non-Hub registry mismatches still fail before login.
  Passwords go through stdin into a temporary private Docker configuration,
  removed after
  that pull on success/failure/cancellation. No login command secrets are logged.
  Private-registry credentials for Dockerfile builds are not supported.
- Ordinary environment names use shell-identifier syntax. Generated action input
  keys additionally accept uppercase `INPUT_*` names with hyphenated input IDs,
  such as `INPUT_PERSIST-CREDENTIALS`. Names containing `=`, NUL or line breaks
  are rejected. Names and opaque string values are passed directly to Docker;
  action code should read hyphenated inputs through its environment API.
- The pinned runner splits entrypoint command strings before delivering them.
  The hook reconstructs quoted/empty arguments without host-shell evaluation,
  but repeated literal spaces are already lost in Docker-action arguments.
  Whitespace-sensitive arguments and custom quoting beyond this subset are not
  qualified. Prefer `INPUT_*` environment values for exact data.

The ordinary shell CLI remains rootless; its flags are not parsed by these YAML
hooks. Compose, remote builders, host-level privileges and multi-architecture
emulation remain outside the supported contract.

## Isolation, cancellation and cleanup

The existing listener/job UID boundary, fixed anonymous-pipe trampoline, private
listener home/credentials, IMDS firewall and lack of an instance IAM role remain.
The overlay changes only the trampoline's profile diagnostic string. Required
GitHub job tokens intentionally delivered to workflows remain job-visible.

Each VM serves one job. Container/network/image labels bind cleanup to its accepted
request; resources from other allocations are refused, and there is no global
prune. Cached Dockerfile main/post builds may share an image ID; cleanup removes
only this allocation’s generated action tags, preserving unrelated references
instead of force-removing the shared image. Failed partial preparation, normal
post-job cleanup and cancellation use idempotent labeled cleanup. Action-only jobs also clean their networks because
they do not get a `cleanup_job` callback. Cancelled Docker clients are followed by
container removal; daemon failure or forced termination still has the independent
VM shutdown deadline. Rootless storage remains bounded to 20 GiB on encrypted,
delete-on-termination EBS. The dispatcher retains its reservation until VM
termination and runner-registration removal are positively reconciled.

Deployment credentials stay in the existing protected downstream job. Download
only the App-selected artifact ID, verify its ZIP digest and bundle/source/native
target, and recheck current default-branch SHA after approval before publishing.
A PR may build and verify but must not deploy.

## Trial and release gate

Use [the synthetic trial fragments](../examples/actions-container-spot/README.md)
in an existing authenticated one-job worker. Run the exact same bundle steps on
Spot and hosted fallback. Do not introduce a separate deployment credential path.

Local tests exercise protocol, option/mount rejection, aliases/ports, health
timeouts, argument/output mapping, registry cleanup, cancellation, foreign-resource
rejection, immutable routing, completion and preservation of shared shell assets
by the container overlay. They do
**not** establish real Spot qualification. The Linux credential fixture also runs
the overlay's actual trampoline when the disposable integration suite is enabled.

Record separate live outcomes for AL2023 checkout/build/dependencies/upload and
verified hosted handoff; both database topologies and never-healthy service;
image and Dockerfile actions (including outputs/logs/nonzero/post actions);
metadata/listener/socket/previous-job denial; forbidden mount/option rejection;
hosted same-architecture fallback; cancellation, broken daemon and interruption;
and unchanged ordinary/shell-only Spot suites. Confirm VM, runner, volume and
network cleanup after every scenario. Keep accounts, App/AMI IDs, endpoints,
raw logs/receipts and organization inventories private in trial reports.

References: [GitHub hook protocol](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/customize-containers),
[service networking](https://docs.github.com/en/actions/tutorials/use-containerized-services/use-docker-service-containers),
[pinned runner hook payload](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Container/ContainerHooks/HookInput.cs),
[rootless Docker boundary](spot-docker.md).

### Actions v15 acknowledged delivery

The reported native v14 smoke passed actions, exact exit 7, posts, artifact
execution and cleanup, but 32 EC2 snapshots retained no records/reports. This
does not locate the historical loss stage. Actions v15 adds an opt-in separate
root uploader with a single-stream temporary grant into the existing private
CloudWatch group. Local recording and best-effort console export remain separate.
See [setup, bounds, credential isolation and the receiving-organization merge
gate](hook-delivery-proposal.md). Runtime must be at most 55 minutes for this
initial grant protocol. Keep #6 draft pending the same-run full-record retention
and resource cleanup check; no live activation was performed here.

The receiving tester subsequently reported that v15 at `ba2fa07` passed the
same-run retention and cleanup gate on retry. The initial SIGTERM/exit-143 record
was also retained, but its source is unknown. The
[qualification record](spot-actions-v15-qualification.md) distinguishes that
result from still-separate CI and failure-mode requirements.

See [worker lifetime and shutdown diagnosis](spot-worker-lifecycle.md) for the
new image revisions, private lifecycle delivery and pending long-running qualification.
