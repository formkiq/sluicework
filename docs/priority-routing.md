# Repository priority routing

The queue has two default classes. Existing running builds finish normally.
Higher-priority requests precede lower-priority requests waiting for the primary pool;
requests within a class use their submission order.

| Class | Repositories | Primary Linux deadline | Next targets |
| --- | --- | --- | --- |
| High | `example-org/application` | 15 minutes | Available Mac, then Spot, then hosted |
| Low | `example-org/documentation` | 60 minutes | Available Mac, then Spot, then hosted |

A Mac is considered only when GitHub reports available capacity. An unassigned
Mac attempt has a separate short queue window, normally two minutes. Once a
worker starts, its execution time does not consume a queue deadline. Test/code
failures are never retried on another machine. The optional Spot tier below can
recover from a positively verified AWS interruption.

## Two deployment modes, one scheduler

Workstation installations use an AWS Lambda dispatcher, a DynamoDB queue and a
one-minute EventBridge clock. The Mac can sleep or disconnect without stopping
queue decisions. An always-on Sluicework installation can run the same Go
scheduler with its local SQLite store instead. Each deployment has a distinct
backend ID; only the backend selected in repository policy processes requests.
Do not activate two different stores for the same backend ID.

Workflows upload a small immutable request artifact and exit. The dispatcher
polls explicitly allowed repositories, authenticates the parent run and artifact,
and records accepted requests durably. No hosted Actions executor sleeps through
a fifteen- or sixty-minute wait. Clock polling means transitions can occur up to
one tick after their deadline.

The dispatcher holds requests in its own queue until a target can accept work.
It reserves targets before dispatching and persists dispatch intent before each
GitHub API POST. A retry discovers the exact existing worker instead of issuing
another POST. Cancellation must prove an attempt was unassigned; an assignment
race fails closed rather than starting a duplicate build.

## Trust and completion

The GitHub App key remains in Secrets Manager in AWS mode, or a protected local
file in server mode. It is never exposed to build jobs. App installation tokens
are limited to the approved repositories and required queue permissions.

Parent artifacts bind repository, source, workflow revision, parent attempt and
required-check ID. The App publishes its selected worker in an App-owned metadata
check. Default-branch completion code authenticates both records and verifies the
worker, immutable artifact digest and bundle hashes. Only a current default-branch
source can deploy through the existing hosted AWS OIDC job. PRs cannot deploy.

Repositories may opt in to builds on additional release branches using an
`additionalBranches` array in the private dispatcher repository entry and the
repository's `.github/sluicework-events.json` policy. Entries are explicit
literal branch names, such as `release/1.0`; wildcard patterns are rejected.
The reviewed coordinator must use the same list when admitting push and PR
events. Both sides must approve the branch: changing workflow YAML alone does
not expand the dispatcher's allowlist. Completion still runs from the default
branch, and additional build branches do not become eligible for publication.

The dispatcher needs Actions write, Checks write and Pull requests read in
addition to existing content/runner visibility. Prepare the infrastructure and
repository workflows before activating these grants and the queue policies.

## Preflight failures and publication recovery

Proved preflight failures retry with backoff before any dispatch POST; possible
POSTs retain their reservation. Blocked publications expose the target owner and
operator action. See [supported, audited publication reconciliation](publication-reconciliation.md)
for exact-version recovery and optional event-driven original-check reporting.

## Dispatch recovery

Worker dispatches request `return_run_details: true` and persist GitHub's returned
run ID before publishing the queue receipt. Later ticks query that run directly
and authenticate its repository, workflow, revision, branch, attempt and exact
request title. A returned ID is a correlation hint, not proof of worker identity.

If the response or its durable save is lost, recovery paginates the worker's
`workflow_dispatch` runs filtered by workflow SHA and branch (at most ten pages
of 100). Recovery requires a valid, stable advertised count, the expected row
count on each page and distinct run IDs. Empty/short pages that contradict the
count, changing counts, repeated IDs, distinct matching runs or an unconfirmed
dispatch retain the reservation and block another dispatch. Older accepted
records and servers returning an empty response use the same recovery path.

Accepted workers are observed and terminal completion callbacks are processed
before discovering new requests. A discovery failure remains an operational
error and pauses admission and new placement for that tick. It does not prevent
that earlier monitoring and completion work. Provider-requested API backoff still
stops additional calls. Completion errors keep that callback pending for retry
while unrelated requests continue through discovery and placement. The tick
still reports those errors, including alongside a later failure; a provider
rate-limit pause continues to stop further GitHub calls.

## Coordinator discovery recovery

Each tick supplements the filtered coordinator scan with at most three recent
unfiltered repository-run pages (100 each) and five direct candidate reads per
repository. This bypasses delays in GitHub's filtered listing index while
preserving workflow ID/path, repository, revision, parent attempt, required check
and immutable request-artifact authentication. Old, mismatched and unauthenticated
snapshots are not admitted. Accepted requests are deduplicated through the same
durable store. Provider-requested backoff still stops further API calls. A busy
repository can exceed the bounded recent window; the ordinary paginated scan
remains in place and retries on later ticks.

A completed coordinator can become visible before its request artifact. Missing
request artifacts remain eligible for retry for 30 minutes from the run's
`updated_at` timestamp (`created_at` for older payloads without it). The deadline
comes from GitHub metadata, so restarting the dispatcher does not renew it.
Unknown or implausibly future timestamps cannot open a retry window. Once a
missing artifact is observed after the deadline, it is negatively cached for the
current peer lifetime. Duplicate request artifacts and invalid metadata remain
rejected; all existing source, required-check and artifact authentication applies.

## Repository status

The admin includes a repository status page with queue precedence, recorded
waiting reasons and CI/deployment evidence. An optional GitHub-authenticated
serverless console reads the durable queue independently of the scheduler.
See [status console setup and visibility limits](repository-status.md).

## Admin controls

After installing a version 3 workflow integration, open **Actions runners →
Repository build placement**. Choose **High** (fifteen minutes) or **Low** (sixty
minutes), the preferred runner, the second runner, and its separate one-to-five
minute assignment window. Save publishes the protected `SLUICEWORK_ROUTING`
repository variable. Accepted requests keep their policy snapshot; edits affect
new requests. Previously saved five-minute high policies remain readable during
upgrades; saving High publishes fifteen minutes. Legacy version 1/2 policies retain their fifteen-minute maximum
and cannot accidentally start a sixty-minute hosted coordinator.

The included `infrastructure/priority-queue/example.json` is a synthetic two-repository
allowlist. Replace every App/installation/repository ID, repository name, heartbeat
commit, backend ID, start time and machine label before deploying. Use real IDs
from the GitHub API and a fixed, reviewed commit for each heartbeat workflow.
The App installation must cover the repositories in your configuration. In
organization sharing mode, the restricted Mac group must match that exact list. The service accepts requests only when their
reviewed integration selects the configured App/backend.

## Personal accounts and registration scope

The dispatcher defaults to `"accountType": "auto"`, using the GitHub App
installation identity to distinguish personal accounts from organizations.
You may pin `"personal"` or `"organization"`; a mismatched installation is rejected.
One dispatcher serves repositories belonging to one installation owner. Personal
accounts use repository runners and never request organization runner permissions.
Repository-scoped external Linux runners also participate in the generic Linux
primary pool. Personal workflows use `runs-on: [self-hosted, Linux]`, without an
organization `group: Default` selector. Queue priorities, fallback deadlines, source verification and the
shared physical-machine reservation remain in effect.

For personal shared workstations, configure the same exact private repository
list in the main admin and install the App on each. The broker advertises approved
capacity using generated repository capability labels, which disappear on pause
or withdrawal. The dispatcher uses these labels to queue a job for another approved
repository while the single idle listener drains and changes registration. It
does not use this mechanism for external or Spot runners. See
[personal account setup](github-actions-admin.md#personal-github-accounts).

For Spot, set `spot.registrationScope` to `"repository"` and omit
`spot.runnerGroupId` (or set it to zero). Each one-job VM registers only with its
job's approved repository. Registration, uncertainty reconciliation and deletion
use that same repository, even when runner IDs overlap. The configured maximum number of
Spot instances is shared across all repositories. Omitting `registrationScope`
preserves the existing restricted organization-group mode. Drain all existing
Spot allocations before changing this scope; a scope change with outstanding
allocations fails closed. Keep AWS/network settings in private deployment storage.

The synthetic `infrastructure/priority-queue/personal.example.json` demonstrates
account selection without live deployment values. Add reviewed private Spot
infrastructure values only when enabling the optional fleet. Personal mode still
requires private repositories; it does not enable public-PR execution on private
workstations.

## Workstation deployment

Requirements: Go 1.26.12 or a newer fully patched Go release, Python 3, AWS CLI v2
and an authorized AWS profile. The build uses the reviewed compiler in `go.mod` by
default. Build:

```sh
scripts/build-queue-lambda.sh /private/tmp/sluicework-queue-release
```

The ZIP is Linux ARM64 and contains an executable `bootstrap`. No build command
contacts AWS or uploads keys. The runtime uses `provided.al2023` with a 55-second
timeout, reserved concurrency one, a 256 MiB allocation and a one-minute clock.
Templates have no public URL, API Gateway or inbound workstation connection.

1. Review and deploy `infrastructure/priority-queue/bootstrap.json` to a dedicated
   test stack. It creates a private, encrypted, versioned code bucket and an empty
   Secrets Manager secret. Both are retained on stack deletion.
2. Approve storing the existing GitHub App PEM in that secret. Use
   `aws secretsmanager put-secret-value --secret-id ARN --secret-string file://ABSOLUTE_PRIVATE_KEY_FILE`
   with an explicit profile/region. Never paste the key into CloudFormation,
   workflow variables, logs or a shell argument. The runtime refreshes its key
   every fifteen minutes; revoke an old key only after the new one is loaded.
3. Upload `dispatcher.zip` to the private code bucket. Record the S3 object
   version. Prepare a change set using `service.json`, with `CodeBucket`,
   `CodeKey`, `CodeVersion`, `AppKeySecretArn`, compact `QueueConfig` JSON and
   `Enabled=false`. Inspect its IAM policy before executing it.
4. Grant the App **Actions write**, **Checks write**, **Pull requests read**,
   **Contents read**, **Metadata read**, **Variables read** and runner visibility.
   Existing runner-management grants remain independent. Queue tokens request
   only read administration and runner permissions, never their write grants.
5. Merge the repository integrations, invoke the Lambda once and check its logs.
   Enable the EventBridge clock and wait for a fresh App-owned heartbeat.
   Let all in-flight legacy coordinators, workers and completion jobs finish
   before upgrading the policies, then publish each repository's `.github/sluicework-priority.json` through admin.
   Until publication, existing repos retain their routing and new repos use
   hosted validation. Activating the variable is the final rollout step.

DynamoDB uses on-demand capacity, point-in-time recovery and a seven-day TTL for
queue records; logs retain fourteen days. A CloudWatch error alarm is included;
connect its actions to the organization's existing incident channel separately.
Storage, Secrets Manager, EventBridge and Lambda have AWS charges. Hosted
submission and verification jobs still consume short Actions jobs. No hosted
executor waits through the queue deadline or the self-hosted build.

## Always-on server deployment

Use a dedicated backend ID and protected absolute state/key paths in a copy of
the example configuration:

```sh
sluicework github-queue --config /secure/sluicework/github-queue.json
```

Set `stateFile` and `privateKeyFile`, restrict the key and database to mode 600,
and supervise the command alongside the normal server. It runs the same engine
with SQLite and a thirty-second polling clock. It requires no AWS account. The
service must stay awake and online. Do not run it on an intermittently available
workstation. When changing backend/store, stop submissions, drain existing work,
and install the new backend binding before publishing its policies; never run
independent stores with the same backend ID.

## Operations and validation

`Sluicework queue` on the source commit shows the accepted class, state and exact
selected worker. A `blocked` state preserves the reservation when a dispatch or
cancellation cannot be proven; investigate the exact worker before any manual
retry. The dispatcher never blindly repeats an uncertain POST. A moved source or
superseded parent attempt is rejected before dispatch. High priority applies to
unstarted work routed through this dispatcher; unrelated direct GitHub jobs are
outside its queue. Sustained high-priority work can delay low-priority work until
its fallback deadline, but never interrupts a running build.

Validate locally with `go test ./...`, `go test -race ./internal/githubqueue ./internal/githubapp`, `go vet ./...`, `node --test integrations/github-actions/priority/*.test.mjs` and `npm ci --prefix web && npm run build --prefix web`. Run `cfn-lint` on both infrastructure templates and
`actionlint` on repository workflows. The shared `queue.mjs` and its tests under
`integrations/github-actions/priority/` are vendored verbatim into each consuming
repository; the other files provide build-only repository adapters. Preserve the authenticated request/receipt contract when updating.


## Public source validation

This public repository runs native Linux integration tests on disposable hosted
x86-64 and ARM64 VMs. Its workflows have no organization-specific App binding,
dispatcher, deployment credentials or self-hosted runner selectors. Linux-only
root/systemd tests must run on disposable machines, not a shared workstation.

Build macOS installers locally with `bash packaging/build-release.sh release darwin/arm64`
or `darwin/amd64`. Run the native Go and installer tests on a trusted Mac;
cross-compilation on Linux cannot validate Darwin execution. This repository
does not schedule GitHub-hosted macOS builds. Organizations can install the
generic integration under `integrations/github-actions/` in their own private
repositories after configuring trust, runner groups and deployment approvals.

## Optional AWS Spot runners

The optional fleet adds a cost-controlled stage after Linux runner and an available
Mac, before GitHub-hosted **Linux**. Existing ARM64 installations retain the v3
worker contract. Explicit native execution uses the opt-in contract described
below. Local-only placement never
starts an AWS machine. There is no hosted macOS fallback.

Each allocation starts one Linux VM for one source-bound build. ARM64 remains
the default; explicit x86-64 requests use their own image and profile. The **shared concurrency
limit is configurable** (default three), including starting, uncertain and
terminating allocations.
A full fleet waits five minutes by default before hosted fallback. While waiting,
the queue summary shows the accepted Spot capacity window, architecture and
deadline. Polling can delay dispatch until the next scheduler tick. Accepted
requests snapshot the profile and deadlines. Disabling admissions prevents new
VMs; existing builds finish within their original lifetime. Lowering the cap does
not interrupt running builds. A verified AWS Spot interruption may fall back only
after the original GitHub worker has stopped; a failing test is not retried.

| Profile | Machine | Resources | Compute bid ceiling |
| --- | --- | --- | --- |
| Small | `c6gd.medium` | 1 CPU, 2 GiB | $0.025/hour |
| Standard (ARM64) | `c8gn.large` | 2 CPUs, 4 GiB | $0.06/hour |
| Memory (ARM64) | `m8g.large` | 2 CPUs, 8 GiB | $0.08/hour |
| x64 Standard | `c6i.large` | 2 CPUs, 4 GiB | $0.06/hour |

These are ceilings, not price quotes. AWS storage, public IPv4, transfer and the
short GitHub submission/completion jobs are additional. Start with Standard and
benchmark the repository: 4 GiB may be insufficient for large browser or Rust
builds. The opt-in `memory` profile offers 8 GiB for those builds, using the approved
ARM64 image and the same shared fleet cap. Update the deployed Spot IAM template
before selecting it for a repository. Accepted requests retain their original
profile; submit a new request to use the larger machine. No instance runs merely
because Spot is enabled.

### Provision once

1. Use the **same AWS account, region and backend ID** as the priority dispatcher.
   Workstation mode uses Lambda; an always-on server can use the same fleet with
   its normal AWS credential provider and a private SQLite state file. Run only
   one dispatcher for a backend; never give independent stores the same backend.
2. Create a dedicated organization runner group, **Sluicework Spot**, private and
   restricted to exactly the dispatcher's approved repositories. Grant the App
   organization Self-hosted runners write. Do not reuse an unrestricted group.
3. Pin a Canonical Ubuntu 24.04 ARM64 EBS AMI (owner `099720109477`, root
   `/dev/sda1`), or a tested account-owned equivalent. Resolve the Canonical image
   through `/aws/service/canonical/ubuntu/server/24.04/stable/current/arm64/hvm/ebs-gp3/ami-id`
   in the deployment region. Confirm that both instance types are available and
   the All Standard Spot vCPU quota allows at least six vCPUs for three Standard
   runners.
4. Review/deploy `infrastructure/priority-queue/spot.json` with the dispatcher's
   existing role name, backend and pinned image. Select `NetworkMode` explicitly:
   `dedicated` (recommended for new stacks) creates a VPC that hosts nothing but runners, with
   two public subnets, an outbound-only HTTP/HTTPS security group and scoped EC2
   permissions, **no VMs**. Never peer that VPC or attach it to a Transit Gateway.
   `NetworkMode=existing` reuses `VpcId` and one to three **public** subnets in
   it instead; build code then runs as a non-root user but can reach any host in
   that VPC, or a peered network, on TCP 80/443. Set `CreateSpotServiceRole=true`
   only if `AWSServiceRoleForEC2Spot` does not already exist. No SSH, instance IAM
   role or NAT gateway is needed.

   There is no default mode, so a routine update cannot implicitly replace the
   running fleet’s network. Upgrading a stack deployed before `NetworkMode` existed: pass
   `NetworkMode=existing` with the same `VpcId` and subnets to keep its resources.
   Switching to `dedicated` replaces the security group and subnets, so first
   disable admissions and confirm zero reservations, then update `QUEUE_CONFIG`
   with the new outputs.

   Before every launch the dispatcher refuses to start a runner unless its
   security group has no inbound rules, allows only outbound TCP 80/443 to
   address ranges, and is in the same VPC as the chosen subnet.
5. Add the resulting immutable infrastructure to the existing `QUEUE_CONFIG`
   (or the server's queue configuration), preserving `since` and all repositories:

```json
"spot": {
  "accountId": "123456789012", "region": "us-east-2",
  "rootDeviceName": "/dev/sda1", "imageId": "ami-REPLACE",
  "subnetIds": ["subnet-REPLACE"], "securityGroupId": "sg-REPLACE",
  "runnerGroupId": 4, "controlRepository": "example-org/application",
  "volumeGiB": 32
}
```

6. Deploy the reviewed dispatcher build. In **Actions runners → AWS Spot runners**,
   verify its fresh App-owned heartbeat, select repository profiles, enable Spot,
   and set the desired nonnegative concurrency maximum (default 3; 0 pauses new admissions). Operational settings live in the primary repository's
   `SLUICEWORK_SPOT` variable and remain available while this Mac sleeps. The admin
   manages all operational settings; immutable AWS networking/IAM remains a
   reviewed infrastructure deployment. Settings changes apply to future requests.

Machines have encrypted disposable gp3 roots, IMDSv2, no reusable AWS/App
credentials, a checksummed official runner, and an independent shutdown deadline
(default 90 minutes, setup included). Workflow steps run as the unprivileged
`runner` account with no supplementary groups, inherited `no_new_privs` and
no access to instance metadata. A pre-existing sudoers grant on a custom image
cannot elevate workflow commands. Custom images must be trusted, minimal Ubuntu
images without privileged services exposed to the runner (including Docker
sockets). A workflow that needs extra packages must use a custom image, not `sudo apt-get`. A job-start hook checks repository,
workflow, source, request and runner labels before workflow steps. The dispatcher
reaps expired/orphaned VMs even when GitHub discovery fails. Uncertain launches
retain their slot and immutable EC2 client token/subnet; never erase fleet state
to recover capacity. Inspect AWS and reconcile the original allocation first.

The fleet's one-job JIT grant is private state: exclude its DynamoDB/SQLite body,
EC2 user data and cloud-init logs from screenshots and support exports. The admin
and check receipts show only public allocation status. Delete a backend's
infrastructure only after disabling admissions and verifying zero remaining
reservations and tagged EC2 instances.

The Spot `region` may differ from the dispatcher region. Deploy `spot.json` in
the **runner region**, attaching its scoped policy to the existing dispatcher
role. DynamoDB and Secrets Manager remain in the dispatcher region. Choose regions explicitly for your deployment and verify all resource ARNs before activation.

For an isolated Linux fallback check, use a reviewed consumer workflow that
exposes placement `cloud-only`. This skips local tiers for that run and tries the
configured Spot profile before hosted Linux. Mac-only jobs must not use this path.

When moving an existing dispatcher, create the replacement with `Enabled=false`.
Stop the old clock and wait for its last invocation to finish. Copy the complete
queue with consistent reads (including accepted requests and receipts), preserving
the backend ID, discovery cursor and repository policies. Verify the copy before
starting only the replacement clock. Retain a private rollback snapshot until
completion checks and runner cleanup have been verified. Never run both clocks.

## Architecture-independent Linux pool

The version 3 primary selector `{"platform":"linux","machineLabel":"self-hosted"}`
uses the existing `Default` runner group and requires only `[self-hosted, Linux]`. It includes available repository-authorized
Linux runners such as `linux-runner-01` and `linux-runner-02` without a custom tag or architecture
label. Offline and busy runners do not count as free capacity. Runner-group
repository permissions still apply, and workflow-restricted groups are not offered
by admin as pool capacity. Build tools use the host's actual architecture;
architecture-specific output targets (such as ARM64 Lambdas) remain explicit. The group boundary excludes reserved Spot registrations and opt-in managed workstation groups, preserving their later-tier admission and pause controls.

Select **Any self-hosted Linux runner** in **Actions runners → Repository build
placement** after upgrading each repository integration and the dispatcher.
The selected Mac, priority class, 15/60-minute windows, short Mac queue timeout,
Spot and hosted fallback remain unchanged. Existing accepted requests retain their
old selectors; activate the new policy only after the supporting code is deployed.
No runner labels, group permissions or credentials need changing.

Confirmed Spot termination receipts remain valid after EC2 ages terminated instances out of its inventory. Cleanup still waits for busy runner registrations and never infers termination from a missing instance. GitHub rejection logs expose only categorized errors and numeric quota/backoff headers.

## GitHub API polling budget

The workstation Lambda processes one clock minute per warm runtime and ignores scheduled events more than two minutes old. Replayed clock events carry no jobs; a fresh clock discovers durable request artifacts and advances saved queue records. Existing durable reservations remain the execution authority across cold starts.

A primary rate-limit response pauses GitHub polling until the provider's reset time. Secondary limits honor `Retry-After`, with a one-minute fallback. Permission and organization IP-policy denials remain errors. This backoff returns successfully to Lambda so asynchronous error retries cannot multiply GitHub calls while quota is exhausted.

Registered coordinator and worker workflow IDs are cached for five minutes, scoped to each repository and filename. Dispatcher heartbeats refresh every two minutes; cached deadlines and existing-record reuse use that same interval. Consumers retain their six-minute expiry. Heartbeats run after acquiring the queue lease, before other scheduler work, with an independent bounded budget. See [dispatcher readiness](dispatcher-readiness.md) for diagnostics, timing evidence and recovery. Repository manifests and protected placement policy are still checked on the next poll. Admin build-history synchronization runs once per minute; runner heartbeat and admission checks retain their existing cadence.

## Native ARM64 and x86-64 Spot execution

Existing ARM64 configuration and accepted work remain readable without migration.
`small` and `standard` keep their current ARM64 instance types and bid ceilings.
The opt-in `x64-standard` profile uses `c6i.large`, 2 vCPUs, 4 GiB RAM and a
$0.06/hour **compute bid ceiling**, not a quoted market price. Storage, IP and
transfer charges are separate. Both architectures share the same configured fleet
reservation cap. See [AWS C6i specifications](https://aws.amazon.com/ec2/instance-types/c6i/).

New native routing uses trusted dispatcher configuration, for example:

```json
{
  "execution": {
    "platform": "linux-arm64",
    "spotProfile": "standard",
    "spotQueueMinutes": 5,
    "artifactTarget": "aarch64-unknown-linux-musl"
  },
  "coordinators": [{
    "file": "ci.yml", "kind": "native", "check": "build", "deploy": false,
    "execution": {
      "platform": "linux-x64", "spotProfile": "x64-standard",
      "artifactTarget": "x86_64-unknown-linux-musl"
    }
  }]
}
```

Place defaults under each repository's `execution`; a coordinator's `execution`
overrides that build kind. Changing architecture requires a matching profile.
The worker's reviewed default-branch manifest must advertise `executionContract: 1`
and the selected platform. Native Linux jobs skip incompatible primary/Mac hosts.
Request uploads and PR inputs cannot choose execution architecture or profile.

Acceptance snapshots the resolved platform, profile, capacity-window policy,
artifact target and primary queue deadline. The Spot capacity deadline is fixed
when that tier begins. Startup and maximum VM lifetime remain separate clocks;
capacity rejection does not consume the runtime of a later successful VM.
A confirmed AWS capacity rejection is cleaned up before a fresh attempt. Wait
until the accepted capacity deadline, then use hosted Linux of the same
architecture. Free ARM64 capacity never satisfies an x86-64 request. Uncertain
launches/interrupted workers retain reservations until reconciled; no fallback
can duplicate an unconfirmed allocation.

For dual-architecture images, retain legacy `imageId`/`rootDeviceName` for ARM64
and add `spot.images["linux-x64"]` with `id`, `ownerId`, `rootDeviceName`. Alternatively
configure both keys in `images`. Owners must be Canonical (`099720109477`) or the
configured AWS account. Before every launch the AMI ID, owner, available state,
architecture and EBS root must match. Set the optional template `X64ImageId` to
the same pinned image; blank preserves ARM64-only IAM permissions. Both image IDs
and approved instance types remain explicitly scoped. Do not change network mode
or registration scope as part of an architecture upgrade with live allocations.

Each allocation uses the official checksummed `linux-x64` or `linux-arm64` runner
package. Registration labels and pre-step hooks verify the requested architecture,
allocation and actual Linux host. Status and App-owned receipts include the
execution platform. Artifact target remains independent: completion verifies the
selected worker, immutable ZIP digest, source identity, bundle metadata and native
target. Keep the existing repository-specific artifact/runtime verifier and
hosted deployment approvals/credentials/concurrency. See the
[native Spot handoff example](../examples/native-spot/README.md).


## Docker-capable Spot builds

The opt-in `x64-docker` profile adds rootless Docker shell steps with a distinct
listener/job identity boundary. Docker requests use their configured Spot wait
and same-architecture hosted fallback; ordinary pools and Macs are not Docker
capacity. Existing profiles stay unchanged. See [setup, supported modes and
qualification](spot-docker.md). All profiles share the admin-configured concurrency
limit (default 3, zero pauses admissions), including uncertain/terminating slots.


## Optional isolated publication

Repositories with dated static content can add [conditional scheduled
publication](conditional-publication.md). This opt-in reconciles a durable
authenticated timetable and live coverage ledger before admitting fresh builds;
it reuses the placement, artifact verification and isolated publication path.

Build-only integrations keep request version 3 and `sluicework-build.yml`.
Publication is opt-in: configure a separate reviewed `workerWorkflow` and a
`publication` rule on the coordinator in the dispatcher's private repository
allowlist. The repository's event policy must contain the same rule. For example:

```json
{
  "file": "publish-request.yml",
  "kind": "publish",
  "check": "publication",
  "deploy": false,
  "workerWorkflow": "sluicework-publish.yml",
  "publication": {"targets": {"site": "website"}}
}
```

`targets` maps a verified upstream build kind to one approved publication target.
An optional `branches` list must be a subset of the repository's approved build
branches; omission permits only the default branch. Additional build branches do
not implicitly gain publication privileges. A `direct` target instead permits a
manual packaging operation with a bounded `operationKey` (for example a release
version or customer build ID). Direct publication still requires the current
approved branch and cannot originate from a PR.

Vendor `publication.mjs` and, optionally, `publication-cli.mjs` beside the existing
queue, events and GitHub API adapters. The coordinator uploads request version 4
and a bounded context artifact containing only explicitly selected non-secret
values. It exits immediately. The request uses the existing authenticated parent
artifact and App receipt, plus either a verified successful upstream build or the
explicit direct operation identity. The enqueue helper requires dispatcher
heartbeat `publicationContract: 1`; enabling it against an older runtime fails
before submission. Keep an existing publication path until a no-write canary
has verified selection, OIDC, artifact authentication and cleanup. Enable only
one path per target.

The selected worker must call `selectedPublication` before credentials, validate
the immutable context artifact, independently authenticate its upstream handoff
and artifact, verify the repository's source-bound bundle, and call
`publicationCurrent` immediately before production writes. The CLI supports
these stages and emits artifact IDs for digest-enforcing downloads. The
`inspect` mode is only for a read-only management job that determines a protected
GitHub environment; the credentialed worker must call normal `select` again on
its actual selected runner. Keep environment approvals and existing release,
overwrite and account guards in the reviewed worker.

Publication skips shared persistent build runners. It selects an approved
ephemeral Spot runner, then the configured GitHub-hosted fallback. With no
eligible isolated capacity, local-only placement fails closed. A future
isolated persistent publisher pool would require an explicit capability and
access policy; build labels alone do not grant publication eligibility.

The durable identity is repository, target, source SHA and operation key.
Repeated coordinator runs cannot replay it. At most one publisher prepares or
executes each repository target. Once a publisher is assigned, a failed,
interrupted or uncertain outcome blocks the target across dispatcher restarts;
it never automatically retries a potentially completed production write on
another runner. Reconcile the target and selected run before resolving that
record. A positively authenticated successful worker releases the reservation;
a stale worker emits a `superseded` receipt without writes. Publication produces
only a small source/run/target-bound `publication.json`, verified separately from
the original successful build check. Build success remains independent of a
later publication failure.


A large private Lambda allowlist may use `QueueConfig` / `QUEUE_CONFIG` encoded as
`gzip:` followed by standard base64 of gzip-compressed JSON. Existing plain JSON
continues to work. The runtime limits decoded input to 128 KiB and rejects
truncated or oversized archives. Deploy a runtime supporting this format before
changing the configuration value; retain the original private JSON for review
and rollback. Compression does not encrypt configuration or grant permissions.

### Delayed EC2 interruption reasons after a failed build

Opt-in memory routes, one runner-loss replacement, and timestamp-bound evidence
grace are described in [Spot runner loss](spot-runner-loss.md). Unchanged routes
keep the original window and defaults below.

A selected Spot **build** run can finish with GitHub `failure` before EC2 makes
its termination reason visible. The dispatcher keeps that result nonterminal for
up to two minutes from the first scheduler observation, using the persisted
`attempt.spotFailure` v1 record. It binds the deadline, original run ID and job
observation to the same VM before the first EC2 lookup, including when that
lookup fails. The window is separate from capacity wait, startup and maximum
runner lifetime; scheduler ticks evaluate its absolute UTC deadline.
Restarts and duplicate ticks do not renew it or release the reservation.

During this window the normal GitHub run/source/attempt authentication still
applies. The fleet rechecks the original allocation, including enriching an
already-terminated receipt whose reason was initially empty. Confirmed
`Server.SpotInstanceShutdown` or `Server.SpotInstanceTermination` observed before
the persisted deadline uses the existing retirement and same-platform fallback
path. A fallback is dispatched
only after positive Spot cleanup, through the existing durable dispatch intent;
the original attempt and its deadline remain in history.

A different terminal reason, or an expired window without confirmed
interruption, finalizes the original GitHub failure. An interruption first
observed at or after the deadline cannot authorize fallback, including a slow
lookup that crosses the deadline. EC2 read errors do not renew the deadline;
cleanup keeps its existing ownership checks. A changed VM
or changed selected worker cannot authorize another run. Successful builds,
explicit GitHub cancellation, and already-started publication safeguards retain
their final/blocking behavior. This does not reopen previously finalized builds.
The queue receipt displays the reconciliation deadline while completion is
deferred; no GitHub-hosted runner waits for it.

## PR cancellation and request admission

After installing a completion adapter that recognizes authenticated PR cancellation,
operators can set `cancelSupersededPRs: true` on individual repository entries in
the private dispatcher configuration. It defaults to false for compatibility.
The dispatcher rechecks the accepted PR identity, head, target branch and parent
attempt. A closed or superseded PR cancels only its exact App-selected worker.
A coordinator cancellation is also propagated after a detached handoff. Parent
workflow concurrency should cancel in-progress PR runs while retaining the
existing serialization of default-branch builds.

Cancellation retains its durable intent and reservation until the worker's
completion is authenticated. An unconfirmed dispatch or VM launch remains
reserved; cancellation is retried rather than starting a fallback. Existing
requests without PR metadata recover their PR number from the original parent;
target-branch changes are detected for newly accepted requests. Publications and
non-PR release operations are excluded. Successful build and publication results
retain all receipt, source, artifact and runner checks. Cancelled work produces
no verified output and cannot publish.

Handoffs created in the last fifteen minutes of the bounded unfiltered run window are authenticated before
historical workflow scans. Direct rereads, immutable request digests, exact check
and source bindings, repository priority, and configured runner policies remain
mandatory. The rotating historical scan retains a reserved share of the discovery
budget. A second bounded pass authenticates the latest two successful run hints
per coordinator regardless of their age, before historical scans. It reserves
at least half its remaining time for backfill, so older handoffs remain eligible. One candidate per coordinator
is reread and authenticated before spending time on another candidate, and idle
repositories skip policy reads in the fast lane. API backoff still stops provider calls. PR freshness checks also have a
separate bounded budget so a slow PR API cannot starve worker completion.

Terminal receipts are published before completion dispatch, including retries
after a failed receipt update. Keep the producer, completion adapter and private
configuration changes staged in that order; enable cancellation only once every
applicable default and release branch has the new adapter.

## Reliable build discovery

**Submission and admission are separate.** The coordinator creates the required
check, uploads an immutable request and exits. New adapters say “Awaiting
dispatcher admission” and show the run and attempt. Older “Build queued”
checks are valid too. The matching App-owned **Sluicework queue** receipt
reports durable admission. A missing receipt can also mean status delivery
failed. Check the store before drawing conclusions. The dispatcher retries
receipt delivery using the same request. Only the existing completion workflow
owns the required result.

Set `discoveryMode` on an individual entry in the private dispatcher
`repositories` list. The default is omitted. Both backends support the same modes.

| Value | Behavior |
| --- | --- |
| Omitted | Ordinary discovery. Transient source and check 404s remain eligible for later polls. |
| `observe` | Keep ordinary admission active. The extra scan records checkpoints and would-admit decisions only. It cannot dispatch or publish a check. |
| `admit` | Use the checkpointed scan for builds in this repository. Publisher coordinators keep their existing discovery and target reservations. |

Refresh the vendored `priority/queue.mjs` for the new submission text. Update
the dispatcher before setting the mode. The local server initializes a
`github_discovery` table. Lambda uses versioned `discovery:` items outside the
active index in the existing queue table. Both stores retain the original
request format with optional timing metadata. Preserve the queue and its
checkpoints across updates. The dispatcher must have read/write access to
those items. No additional runner or deployment permissions are needed.

### Canary and rollback

1. Use a synthetic repository with no publication, deployment credentials or
   production routes. Establish a baseline with ordinary discovery. Record
   artifact timestamps, first durable observations, provider request counts,
   receipt and worker IDs and missing attempts. Record unknown times as unavailable.
2. Set `discoveryMode` to `observe`. Compare `would_admit` events with ordinary
   admissions for the same repository ID, run, attempt and coordinator kind.
   Include reruns, a listing delay and simultaneous PR and branch builds.
   Observation still uses GitHub read quota. Stop if backoff or sweep lag grows.
3. Set only that repository to `admit`. Repeat the batch and restart the
   dispatcher during backfill. Compare admission delays, API calls, missed
   attempts and duplicate counts. Require one durable admission per eligible
   attempt and no duplicate dispatch. Confirm worker checks and artifacts.
4. To roll back, remove the field and reload the same dispatcher. Leave the
   queue, reservations, receipts and backoff intact. Never run two independent
   owners or replay work to compensate for uncertain status.

The new scan shares the existing 20-second maximum discovery budget and takes
at most half of it. It rotates repositories and listing sources. It considers
repository artifacts, unfiltered runs and successful completions in configured
workflow listings. Each source rereads page one, overlaps the preceding page
and advances a 50-item cursor with its pending hints. Backfill can fill up
to 450 hints. First-page listings can use another 50 slots. Each pass processes
up to 12 distinct attempts, alternating two new arrivals with one older retry
when both queues are busy. First-page arrivals keep their place through later
ticks and restarts until their first processing attempt. After that, even if
they reappear on page one, retries share the historical budget.
Before listing again, each scan checks up to 12 outstanding saves against the
durable queue. Confirmed admissions free pending slots even if a receipt failed.
A separate cache remembers up to 150 admitted attempt keys for 15 minutes.
After eviction the durable queue still prevents duplicate admission.
Saturation holds the affected cursor. If the request
artifact disappears during discovery revalidation, the dispatcher defers the
attempt and repeats authentication on the next eligible scan. Inspect stalled sweeps before expanding the canary.

Repository listings can temporarily disagree with `total_count`. The scanner
keeps visible hints, retries the cursor page once with the usual overlap on
the next eligible pass, then advances on a repeated discrepancy. It probes
the next page even at the advertised end. A timeout leaves the cursor and
retry state available for the next pass. When the overlap page has been
processed in full, the checkpoint ties its hints to the current cursor.
If that cursor read times out, the next pass refreshes page one and then
reads the cursor directly. A failed overlap or a count mismatch still
requires overlap on retry. Older checkpoints resume with a full overlap.
The listing budget and per-run validation remain unchanged.

A completed sweep records traversal
of the visible listings and does not prove GitHub exposed every request.

A hint grants no authority. The current parent attempt, repository, configured
workflow, policy, source, PR ancestry when applicable, check, request archive and
digest must pass the same admission checks. The later of the configured start
and seven days ago remains the creation cutoff. The 15-minute optimization
in ordinary discovery is not an expiry. A fresh artifact cannot override the
parent cutoff. Extra artifacts, including older-attempt request files, fail the
strict manifest check. Do not delete evidence to make an attempt pass.
A prior receipt without its durable row requires investigation.

The status view separates submission-to-admission delay from time waiting for
a worker. Admission uses the timestamp written with the successful queue insert.
Worker start comes from GitHub job data. Queue ordering and placement deadlines
still use the original request artifact creation time. Legacy rows may have no
timing data. See [diagnosis and rescan](dispatcher-readiness.md#diagnose-a-missing-build).
