# Docker on ephemeral Linux Spot runners

Current development images are **shell v10 / Actions v19**, pending the
[long-running shutdown qualification](spot-worker-lifecycle.md). Earlier image
revisions and live-trial reports below describe historical qualification; rebuild
both matched images for the new dispatcher and drain older Docker allocations.

The opt-in `x64-docker` profile implements Docker shell steps on native Linux
x86-64. Existing ARM64 and x86-64 profiles retain their behavior and do not gain
Docker access. Live Spot and AL2023 qualification is required before production
activation; a normal shell `docker run` does not qualify GitHub container jobs.

## Routing and configuration

Upgrade both the admin and dispatcher before selecting new profiles or increasing
the maximum. The admin refuses unsupported settings from an older dispatcher.
Select `x64-docker` in the admin's **AWS Spot runners → Repository profiles**, or
set `execution.spotProfile` in trusted repository/coordinator configuration.
The repository's protected default-branch `.github/sluicework.json` and completion
policy must both advertise `capabilities: ["docker-shell-v1"]` and execution
contract 1. A request artifact or workflow input cannot grant this capability.

Accepted work snapshots `linux-x64`, the profile and capability, artifact target,
and capacity window. Docker work goes directly to its qualified Spot tier;
ordinary Linux pools and the Mac do not satisfy this capability. Full/unavailable
Spot capacity uses the configured Spot wait, then hosted `ubuntu-24.04` x86-64.
A disabled fleet uses hosted fallback. Local-only policies still forbid cloud.

**Maximum simultaneous Spot runners** is a nonnegative admin setting shared by
all profiles and repositories. The default remains 3; there is no hard-coded
three-runner ceiling. Zero pauses new admissions. Starting, uncertain, busy and
terminating reservations count. Lowering the maximum never discards reservations
or interrupts existing jobs. AWS quotas, the dispatcher's polling/API budget and
private state storage capacity remain operational limits. Storage saturation
fails closed before another VM is launched; it does not release occupied slots.
The current single-record stores have a 300 KB serialized-state budget.

## Reviewed image and readiness

Build a new private AMI on a **clean disposable Ubuntu 24.04 x86-64 builder**, using
[infrastructure/spot-docker-image/bake.sh](../infrastructure/spot-docker-image/bake.sh).
Never run the recipe on an existing runner or workstation. It installs pinned
Docker CE/rootless extras 29.10.1, containerd 2.4.2-4 and Buildx CLI 0.39.1 from
Docker's signed repository; the Buildx plugin is used by ordinary `docker build`
with the daemon's default builder, not a separate builder fleet. Package versions
are held. GitHub runner 2.338.2 is pinned for the reviewed worker IPC protocol,
with automatic updates disabled for this profile. Requalify and version the image
when changing the runner, Docker, bootstrap assets or isolation helper.

The recipe installs assets and an image manifest; it does not create AWS resources
or publish an AMI. Bake an account-owned, single-EBS-root AMI, tag it
`sluicework:image-version=ubuntu24.04-docker29.10.1-v10`, and retain its exact ID and
build record privately. The manifest records compiled helper/probe hashes. Add
that image to the reviewed Spot template's optional `DockerImageId` parameter and
private dispatcher configuration:

```json
{
  "dockerImage": {
    "id": "ami-00000000000000003",
    "ownerId": "123456789012",
    "rootDeviceName": "/dev/sda1",
    "version": "ubuntu24.04-docker29.10.1-v10"
  },
  "volumeGiB": 32
}
```

This is an infrastructure fragment, not a complete dispatcher configuration. AMI
owner, architecture, state, version tag, root device and absence of extra disks
are checked before launch. The dispatcher hashes the reviewed runtime source;
startup rejects mismatching image assets. Original image permissions stay valid.

Before the listener connects, the actual job identity under `no_new_privs` checks
the rootless server, pinned version and native architecture. It builds/runs a tiny
scratch image, tests a workspace bind mount and `docker cp`, and probes credential
and metadata denial from a container. A failure shuts down the VM without making
the runner available. Existing startup timeout, independent maximum lifetime,
positive cleanup and hosted fallback apply. Once a job has been accepted, a
Docker command/build failure is a job failure, not an automatic retry elsewhere.
The pre-step hook checks daemon health again. Readiness diagnostics (profile,
image/Docker version and isolation result) are recorded in the root-only
`/var/log/sluicework-docker-readiness.json` and startup console output; they contain
no JIT grant. Unknown launch/termination outcomes continue to retain reservations.

## Job credential isolation

The listener runs as `sluicework-agent` with a private home, temporary directory,
logs and runtime authentication. The workflow worker and rootless daemon run as
`runner`, a distinct UID with no listener-group membership. Their runtime copy
contains no listener credential files. Named workspace ACLs allow the listener
to manage work without making the job a member of its group. A separate named
`r-x` ACL on `/home/runner` lets the listener enumerate workspace parents, as the
pinned runner requires; it grants neither home writes nor recursive/default home
access. Listener credential directories retain their private ownership and modes.

A small root-owned setuid trampoline is executable only by the listener group.
It accepts only the pinned worker's two inherited anonymous pipe descriptors;
it accepts no command, path, identity or environment from a caller. It closes
other descriptors, clears the environment, drops groups/UID/GID and sets
`no_new_privs` before executing the fixed worker binary. A signal proxy preserves
cancellation across the UID boundary. The job cannot invoke the trampoline,
read/trace the listener or traverse its credential directory. This boundary is
in place before GitHub prepares any job steps or containers.

Only trusted bootstrap/the listener may run outside `no_new_privs`: the listener
needs its constrained identity-switching helper, and rootless startup needs
`newuidmap`/`newgidmap`. Workflows cannot start a user systemd/D-Bus service to
bypass this boundary. Docker's manual rootless launcher is supervised separately
by root; it exposes no rootful socket or TCP listener. Neither identity may have
a sudo policy. Subordinate UID/GID mappings exclude root and the listener.

Docker uses a private Unix socket, disposable data and an independent shutdown
deadline. All egress owners, including mapped subordinate identities, are denied
IPv4/IPv6 instance metadata. There is no instance IAM role. The 20 GiB filesystem
for images, layers, volumes and build cache sits inside the encrypted, bounded
root EBS volume (minimum 32 GiB). Disk exhaustion fails the job; no host privilege
or extra persistent volume is granted. Logs rotate. VM termination deletes the
root volume, and positive registration removal is required before reusing its
slot. Used VMs, runtime copies and daemon state are never baked into another AMI.

Job tokens intentionally delivered by GitHub remain available to job code.
Keep deployment credentials in a separate downstream hosted job with its existing
protected environment, approval, OIDC scope and concurrency controls.

## Supported modes (`x64-docker`)

| Mode | First-release contract |
| --- | --- |
| Shell `docker build`, `run`, `create`, `cp`, cleanup | Implemented; qualify on the reviewed image before activation |
| Dockerfiles/default daemon builder | Implemented; native x86-64 only |
| Workspace bind mounts and output export | Implemented; use ordinary local absolute paths |
| Default bridge and `--network=none` | Probe/first-release networking; outbound HTTP/HTTPS follows the VM policy |
| `jobs.<job_id>.container` | Not supported; container hook rejects setup |
| `services` | Not supported; container hook rejects setup before service startup |
| Docker-based actions | Not supported; container hook rejects them |
| ARM64 Docker, emulation, separate Buildx builders | Follow-on work; no architecture substitution |
| Host networking/PID/IPC namespaces, privileged/device mounts, remote Docker, external volume drivers, shared caches, Compose/Swarm | Not supported; host-level privileges are never added to satisfy flags |
| Docker cgroup CPU/memory flags | Not qualified in this manually supervised rootless mode; do not treat them as hard limits |

Unsupported ordinary CLI flags are not a security policy parser: workloads must
stay within this contract. Rootless UID boundaries, protected files, metadata
firewall and VM limits apply regardless of flags. Container customization hooks
explicitly reject GitHub's three unqualified container modes.

## Artifact trial and deployment handoff

[examples/docker-spot](../examples/docker-spot) contains a synthetic C build and a
worker fragment. Supply a reviewed AL2023 image **digest**, build inside it, export
`dist/bootstrap`, and execute it in a fresh container of the same target image.
The same steps run on Spot and hosted x86-64, producing the same bundle format.
Record `x86_64-unknown-linux-gnu` as the artifact target independently of runner
architecture; retain the application's existing runtime verification suite.

Use the existing App-authenticated completion receipt, selected artifact ID,
ZIP digest, bundle/source/target verifier and current-default-branch gate before
the downstream job. PRs build and verify without deployment. No deployment
credentials belong in the Docker build VM. See [native handoff](../examples/native-spot/README.md).

Before advertising this profile, record live results for AL2023 execution and
handoff; occupied/unavailable Spot fallback; a broken daemon before readiness;
cancellation and interruption teardown; host/container credential, socket and
metadata denial; and unchanged non-Docker work. Check EC2, registration and disks
for leftovers. Each newly advertised GitHub container mode needs a separate real
workflow test covering preparation before the first step and service networking.


The privilege split follows the official runner's [anonymous-pipe worker protocol](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Common/ProcessChannel.cs).
See Docker's [rootless prerequisites](https://docs.docker.com/engine/security/rootless/),
[manual daemon and resource-limit notes](https://docs.docker.com/engine/security/rootless/tips/),
and GitHub's [container customization lifecycle](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/customize-containers).

## Validation status

[Linux CI at `103b1e5`](https://github.com/formkiq/sluicework/actions/runs/46308420656)
passed on x86-64 and ARM64. It exercised the real credential-isolation trampoline
in disposable Linux containers: distinct job UID, zero effective capabilities,
`no_new_privs`, inaccessible listener credentials/environment, inherited pipe
communication and cancellation forwarding. The existing non-Docker bootstrap,
metadata firewall and service installation checks also passed. ARM64 here tests
the generic identity boundary; it does not enable an ARM64 Docker profile.

A real baked-AMI rootless daemon, native AL2023 Spot build, hosted artifact handoff
and live cancellation/interruption cleanup are still unverified for this Docker
profile. Do not treat the identity fixture as a real GitHub job or Docker runtime
qualification. Follow the trial checklist before activation.


The separate [Actions-container follow-up](spot-actions-containers.md) adds an
experimental image/profile for YAML job containers, services and Docker actions.
It does not extend this shell-only profile or qualify those modes automatically.

## Listener parent-directory ACL image revision (v6)

The pinned runner's
[permission check](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Sdk/Util/IOUtil.cs#L397-L423)
enumerates the workspace and every parent. Traversal-only mode `0711` on
`/home/runner` is insufficient. The v6 bootstrap applies
`setfacl -m u:sluicework-agent:r-x /home/runner` before the existing workspace
management ACL, then tests parent enumeration as the listener UID with
`no_new_privs` before listener connection. It does not grant home write access,
change group membership, recursively expose children or alter credential ACLs.
POSIX ACL mask bits can change the mode shown by `stat`; unrelated users still
cannot list the home, and the owning-group ACL retains traversal-only access.

The Linux kernel fixture invokes the shipped helper. Its negative control proves
that the old setup can list the workspace but cannot list the home. After setup,
the listener can enumerate every parent and manage work, but cannot write the
home or read/list the job's private temp directory. The job still cannot read
listener credentials or environment, invoke the privileged helper, or gain
listener groups. These checks run separately for both profiles in the stack.

The reported diagnostic reached “Listening for Jobs” after the ACL change while
job credential reads remained denied. That is not the full native Spot build
and handoff qualification. Rebuild matched v6 shell and Actions images, qualify
the shell first, then the Actions image. The reported trial configuration was
restored; this source change does not activate a fleet or modify private config.

### Retained v5 canonical one-job grant fix

The v5 parser accepts GitHub's canonical `Ephemeral: "True"` and `AgentName`
fields. Boolean strings are compared case-insensitively, and native JSON
`Ephemeral: true` is also accepted, matching the pinned
[RunnerSettings types](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Common/ConfigurationStore.cs).
It does not use truthiness: false values, numbers, unknown string forms, missing
fields, duplicate/case-conflicting keys and wrong protected-field casing fail
closed. The granted `AgentName` must exactly match the immutable allocation label
before any grant files are written.

Only the three approved JIT file names are decoded. Credential file bytes remain
opaque and unchanged. The settings file retains canonical property names;
`Ephemeral` and `DisableUpdate` become JSON `true`, and `WorkFolder` is forced to
the isolated job directory. No lowercase aliases are inserted. Portable tests use
a fully synthetic PascalCase/string-boolean wire fixture; real grants must never
be copied into tests, PRs or diagnostics.

The reported v4 diagnostic passed the full shell readiness probe, but the live
worker stopped before listener connection because its authentic JIT settings
were rejected. Hosted Docker/handoff success and verified cleanup do not qualify
native Spot execution. The fleet was reported disabled after the trial; these
source changes do not activate it. Rebuild fresh v6 shell and Actions images with
matching dispatchers because the parser is a hashed baked asset. Qualify the
shell on actual AMD64 Spot first, then the separate Actions image. Do not reuse
older AMIs with a v6 dispatcher or patch a running allocation.

### Retained v4 executable scratch probe fix

The v4 image fixes a post-build execution failure: `Path.write_bytes` creates a
new host context file without the baked binary's executable bits. The generated
Dockerfile now uses `COPY --chmod=0555 probe /probe`. The source context remains
non-executable so the regression exercises the actual image-mode fix.

Native Linux CI builds that generated scratch image and executes `/probe` as a
non-root container user with `no_new_privs`. Its negative control builds the old
plain-COPY image successfully and requires container startup to fail with
permission denied. This CI compatibility check uses the CI daemon; it does not
qualify the production rootless daemon. The live shell worker fragment reruns the
full baked probe as the actual rootless job identity, including build/run,
workspace mounts, `docker cp`, credential and metadata checks. Hosted fallback
does not run or qualify this rootless regression.

Bake fresh v6 shell and Actions images with their matching dispatchers. Asset
hashes change, including #6's copied `shell-probe.py`. Run the shell fixture on
actual AMD64 Spot first, verify source/artifact handoff and positive VM, volume
and registration cleanup, then qualify the separate Actions image. Readiness
still gates listener connection; the offline registration can exist earlier.

### Retained v3 bootstrap fixes

The v3 revision fixes the stock Ubuntu daemon launch and readiness path. Bake
installs `procps`, and the daemon's clean PATH includes system `sbin` directories
so RootlessKit's `nsenter` can find `sysctl`. It explicitly selects
`native.cgroupdriver=cgroupfs`: in rootless Docker this disables systemd cgroup
management and reports `CgroupDriver=none`. The job identity receives no user
systemd/D-Bus service. Docker CPU, memory and PID cgroup limits remain unsupported;
the selected VM and disposable filesystem bound capacity and storage. This mode
still needs live qualification with the pinned Docker release on the stock AMI.
See [Docker's rootless resource-limit guidance](https://docs.docker.com/engine/security/rootless/tips/#limiting-resources).

Startup polls `docker info` for at most 90 seconds using a monotonic deadline.
An individual five-second call timeout is transient within that deadline. Socket
readiness alone is insufficient: the existing scratch build/run, workspace mount,
copy, credential and metadata probes must pass as the unprivileged job identity
with `no_new_privs` before the listener connects. Readiness reports the cgroup
driver/version and storage driver, and rejects an unexpected mode.

On daemon or container-probe failure, root-only mode-0600 diagnostics are written
to `/var/log/sluicework-docker-startup-failure.json`: stage, bounded/redacted last
probe error and the bounded rootless-daemon journal tail. That redacted report is
also emitted into the private boot log before shutdown so it can be retrieved
through EC2 console diagnostics. Listener configuration and raw logs are never
printed, and reports are not copied to queue receipts. Keep these diagnostics
private; sanitize any excerpts shared with reviewers. Offline GitHub registration
may exist during provisioning; accepting jobs remains gated on all probes.

### Retained v2 identity-policy fixes

The v2 image creates locked system accounts with explicit private primary groups,
`/home/runner` + `/bin/bash` and `/var/lib/sluicework-agent` + `/usr/sbin/nologin`.
System-account creation does not auto-allocate subordinate identities. Bake checks
both mapping files before writing either, refuses existing ownership/overlap, then
assigns `231072:65536` exclusively to `runner` in each. Startup rechecks the exact
mapping and every other owner's ranges, including numeric owner aliases.

The reviewed sudo output family is Ubuntu's `1.9.15p5`; bake records the installed
Ubuntu package revision and startup requires that exact revision and upstream
version, and reports it in readiness diagnostics. This records distribution security backports rather than freezing an
unpatched upstream tarball. Rebuild/requalify when the package changes. Both bake
and startup require `visudo -c` to succeed, then query each account with
`LC_ALL=C sudo -n -l -U ACCOUNT`. Only exit 0, empty stderr and the single explicit
account-specific denial are accepted. Grants, command-specific checks, malformed
output, policy errors and timeouts cannot establish absence of sudo access.

The shared recipe and startup code apply to shell Docker and any container overlay.
Publish the rebuilt v6 image and matching dispatcher together: runtime asset hashes
change, so an older AMI is incompatible with the new dispatcher. Update the private
AMI ID/version and reviewed launch permission as a coordinated change. Pause new
admission and positively reconcile unstarted v1/v2/v3/v4/v5 Docker allocations before upgrading;
do not discard uncertain registrations or VM reservations. Keep the previous matched
release/image/configuration together for rollback. Ordinary non-Docker profiles do
not change. Do not retrofit new credentials or hashes into an already used VM.

Qualification must bake from stock Ubuntu 24.04 without account/sudo workarounds.
Use an account-owned AMI with one encrypted, delete-on-termination EBS root at
`/dev/sda1`. Run shell-only and Actions-container trials separately; prove actual
EC2 Spot assignment and native architecture, authenticated artifact/source/target
verification and the hosted completion handoff. On success, failure, cancellation
and interruption, positively confirm VM termination, attached-volume deletion and
GitHub registration removal. Local policy fixtures do not qualify live Spot.

Portable policy regressions run without invoking host sudo or changing accounts:

```sh
python3 -B internal/awsspot/testdata/docker-identity-policy.py internal/awsspot/docker/prepare.py
go test -race ./internal/awsspot ./internal/spot ./internal/githubqueue ./internal/githubapp
```

On a disposable Linux Docker host, the native fixture executes the actual bake
account commands and sudo policy queries against Ubuntu 24.04:

```sh
SLUICEWORK_TEST_SPOT_BOOTSTRAP=1 go test ./internal/awsspot -run TestUbuntuBootstrapDockerIdentityPolicy -v
```

This fixture installs no Docker daemon inside the test container and makes no
GitHub/AWS calls. The existing hosted Linux integration workflow includes it.


The offline Ubuntu fixture explicitly maps its own hostname to loopback. This
avoids DNS warnings caused by `--network=none`; it does not suppress sudo errors
or relax the production check. Fixture failures retain bounded command, exit-code,
stdout and stderr diagnostics. Keep real AMI diagnostics private. Production
Ubuntu/Spot verification must check the actual hostname resolution before baking;
a sudo hostname warning remains a startup failure requiring an environment fix.

Pinned Docker profiles resolve the exact official GitHub runner release tag and
native-architecture asset checksum before requesting JIT registration. The package
cache is keyed by architecture and version. A newer entry in the mutable runner
application list cannot silently replace a reviewed pin; invalid/missing release
metadata fails before registration. Unpinned ordinary profiles keep their existing
architecture-based download selection.

### Verify the receiving organization's exact stock AMI

From the same reviewed source checkout on the disposable stock Ubuntu 24.04
x86-64 instance used for the bake, before making image changes:

```sh
sudo python3 -B infrastructure/spot-docker-image/verify-stock-identity.py preflight
```

After running the reviewed shell or container image recipe on that clean builder:

```sh
sudo python3 -B infrastructure/spot-docker-image/verify-stock-identity.py after-bake
```

The verifier checks the actual AMI hostname resolution and qualified sudo package;
after bake it also checks distinct account identities, homes/shells/groups,
exclusive subordinate ranges, sudoers and both explicit denials against the baked
package manifest. It does not install software, repair hosts, change accounts or
policy, call AWS APIs, or launch resources. Run it on the exact stock AMI selected
for Spot, not just an Ubuntu container. Keep its output and the selected AMI ID,
region, instance identity and source commit in private trial records. Neither this
script nor passing Linux CI qualifies the complete Docker/Spot path.

Once shared Linux CI is green, qualify the rebuilt v6 **shell** image on live Spot
first, including native artifact/handoff verification and cleanup. Only then run
the stacked job/service/action-container trial. Report sanitized pass/fail and
commit/profile versions; do not publish raw AMI diagnostics or infrastructure IDs.

See [worker lifetime and shutdown diagnosis](spot-worker-lifecycle.md) for the
new image revisions, private lifecycle delivery and pending long-running qualification.
