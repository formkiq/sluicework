# Conditional scheduled publication

Sluicework can release approved static content when it becomes due, without
starting daily discovery builds. A due instant is **dispatch eligibility**, not
an exact live-site activation time. Capacity admission, a fresh render, bundle
verification and protected publication follow that instant.

The feature is disabled unless the private dispatcher configuration sets
`conditionalPublication: true`. Existing configurations, PR builds, ordinary
schedules, placement policies, capacity limits and deployment approvals retain
their behavior. Ordinary cron schedules continue to mark offline slots missed;
publication reconciliation independently catches up outstanding occurrences.

## Ownership and durable state

Exactly one configured dispatcher backend owns each repository/target. Both the
always-on SQLite dispatcher and the serverless DynamoDB dispatcher implement
the same conditional lifecycle. The existing scheduler clock drives reconciliation;
there is no additional always-on worker, per-article cron workflow or AI call.

Publication state is separate from seven-day queue records. It includes the
accepted complete manifest and original bytes/digest, selected-run provenance,
generation, occurrence ledger, next due instant, current release and attempts,
four previous snapshot metadata revisions, and twenty recent release outcomes.
Confirmed coverage survives index replacement and unrelated commits. Changed
dates create new occurrences; renamed paths keep the content identity. Removed,
drafted, rescheduled and expired pending occurrences are retired with history.

SQLite commits the complete state with a revision guard. DynamoDB writes private
immutable chunks below the item-size limit, then conditionally swaps one head;
an incomplete upload never replaces the accepted snapshot. Current chunks have
no TTL. Three storage revisions remain readable, and a bounded janitor checks
authoritative heads before deleting abandoned uploads older than a day. A lost
head-write response never deletes possibly committed chunks. State growth beyond
twelve MiB fails visibly rather than discarding confirmed history.

The idle path reads bounded indexed summaries only. It makes no additional
GitHub, worker, content-scan, image-processing or model calls. Existing queue
discovery and health traffic remain independent. Idle counters accumulate in
memory and are saved with the next state transition; there is no per-minute
outcome history. Active targets rotate through a bounded reconciliation budget
after existing worker observation and completion processing. Provider backoff
continues to stop further GitHub calls.

## Repository contract

Vendor the current files in `integrations/github-actions/priority/` into the
repository's reviewed adapter directory. Install a reviewed
`.github/sluicework-publication.json`; the synthetic starting point is
[the example policy](../examples/conditional-publication/sluicework-publication.json).
The protected dispatcher allowlist must independently approve the build
coordinator, repository ID and default branch. The target's branch, workflow
filenames, origin, inventory path and Hugo/timezone-data pins must match the
reviewed repository policy. Changing an input cannot grant these capabilities.

The normal coordinator accepts two optional string inputs:
`sluicework_publication_request` and `sluicework_publication_target`. For these
requests, its run name must be exactly:

```yaml
run-name: >-
  ${{ inputs.sluicework_publication_request && format('Sluicework release {0} @ {1}', inputs.sluicework_publication_request, github.sha) || github.workflow }}
```

Use the updated `enqueue.mjs`. Human manual dispatch remains separate. Automation
requires an App-owned admission on the exact source, its backend/target/intent,
and the exact selected coordinator run. The dispatcher independently derives
the authenticated App's bot user ID; an arbitrary configured bot cannot qualify.
Selection may briefly wait for its durable run-ID acknowledgment, not for build
capacity. The root coordinator then exits through the existing queue handoff.

Install [the metadata-only workflow](../examples/conditional-publication/publication-index.yml)
at the configured filename. It authenticates the selected metadata intent before
generating an index. It renders no website or image library. A successful normal
protected-branch worker can supply the same index, coalescing an unnecessary
metadata refresh while that build is still active. PR/fork workers cannot ingest
production publication state.

### Complete manifests and Hugo extraction

Version 1 is a complete desired-state snapshot, including past and future
non-draft managed pages. Required fields extend the illustrative specification
with `complete: true`, `entryCount` and timezone conversion probes. Limits are
10,000 entries and two MiB decoded JSON. Duplicate keys/identities, unknown fields
or versions, missing dates, unsafe canonical paths, inconsistent provenance and
out-of-order source revisions are rejected without replacing valid state.

Configure explicit managed `sections` and a persistent front-matter parameter,
such as `params.publicationId`. Missing IDs fail; filenames, paths and Hugo's
default translation key are not used as a rename-stable fallback. The service
never edits articles or assigns dates. The Hugo adapter uses the repository's
exact pinned executable, production configuration/environment and effective
page model for aliases, cascades, drafts, languages, render eligibility, dates
and permalinks. The qualified executable pin is Hugo 0.170.1; qualify other
versions with the same real-Hugo fixtures before changing that pin.
Official release commit suffixes and build metadata are normalized to that
release number; development and prerelease versions do not satisfy the pin.
Managed articles include leaf pages and file-backed branch bundles
(`_index.md` and `_index.html`). A branch bundle with an explicit stable ID or
resolved publication date must supply both. Undated structural listings without
an ID remain navigation. HTML content must already be allowed by the reviewed
site configuration; extraction preserves that security policy.

```sh
PUBLICATION_TARGET=site HUGO_TZDATA_VERSION=utc \
  HUGO_CONFIG_FILES='["hugo.toml"]' \
  node scripts/sluicework/conditional-cli.mjs manifest
```

Upload `$RUNNER_TEMP/sluicework-publication/publication-manifest.json` separately
as `sluicework-publication-manifest-site-1`, with one-day retention and
`if-no-files-found: error`. Do not put the private timetable in the site bundle,
web root or a broadly uploaded temporary directory. The producer's metadata
pass materializes Hugo’s effective configuration and resolved content mounts,
then renders only small metadata templates. It includes renderable unlisted
pages and excludes headless, render-never and non-HTML pages. Repository/theme
content templates, shortcodes and static assets are not rendered or copied. Metadata-only flags do not change production build settings.

Entries include `contentId`, `language`, resolved `publishAt`, optional
`expiresAt`, and site-relative `canonicalPath`. The generator records its version,
Hugo and timezone-data pins and the zone's UTC offsets at publication instants.
The scheduler checks those offsets against its own IANA rules. Explicit offsets
remain instants; mismatched timezone rules fail visibly. Offset-free dates are
resolved by Hugo in the reviewed zone, never by a second front-matter parser.

The dispatcher authenticates the selected workflow/run/attempt, exact source,
artifact ID and ZIP digest. This metadata transport has separate bounds; the
small existing queue request limits are unchanged. The accepted timetable is
durable before an App-owned `Sluicework publication index` acknowledgment appears.
Artifact retention can expire after that acknowledgment without losing dates.

### Fresh bundles and protected publication

A due release snapshots the sorted occurrence set, generation, index digest,
expected source and release UUID. Normal queue admission snapshots the existing
capacity policy. It persists intent before
dispatch, requests and saves the returned run ID before publishing approval,
and otherwise reconciles the exact correlated run with bounded pagination. Lost
responses retain the reservation; they never authorize another dispatch.

New coordinator intents record a versioned `preflight` / `post-possible` boundary
before the dispatch POST. A failed preflight revalidates the same intent after
backoff; it does not consume another execution attempt. Pause and source changes
are rechecked before POST. An ambiguous boundary write, lost POST response or
legacy dispatched intent without phase evidence stays uncertain across restart.
Optional phase fields require no store migration; restore validates their shape
and remains paused. Older dispatchers cannot interpret this retry evidence: stop
admission, reconcile outstanding intents and use a reviewed rollback before
running an older binary against this state.


Generate the actual site in an empty output directory at an authoritative clock:

```sh
PUBLICATION_TARGET=site HUGO_TZDATA_VERSION=utc \
  PUBLICATION_SITE_ROOT="$RUNNER_TEMP/site-render" \
  node scripts/sluicework/conditional-cli.mjs render
```

The command performs a fresh production render without future/draft/expired
flags. It writes the public inventory at the configured site path, verifies
each claimed page exists in the actual output, and writes private build evidence
to `$RUNNER_TEMP/sluicework-publication/publication-build.json`. Package the site
and that build evidence through the repository's existing verified bundle format;
exclude `publication-manifest.json`. Images and independently verified unchanged
runtime packages may still use existing caches. A complete pre-boundary site
bundle cannot satisfy a release even at the same SHA.

The existing completion workflow verifies the selected build and enqueues its
separate isolated publication worker. Updated `publication-cli.mjs enqueue`
propagates the authenticated conditional reference automatically. All attempts
share the release identity; individual safe publisher attempts retain distinct
operation keys. Ordinary push publication uses the same target reservation.

The publisher authenticates selection/context/upstream artifact and verifies the
bundle with the repository's existing suite before credentials. Set
`PUBLICATION_BUNDLE_MANIFEST` and `PUBLICATION_INVENTORY` to the verified files and
run `publication-cli.mjs evidence`. This binds the exact artifact ID/digest,
worker, source/workflow revisions, render time, inventory digest and accepted
index. Keep `publication-cli.mjs current` immediately before production writes,
the existing protected environment/OIDC role, and deployment concurrency guards.
Publish the exact verified files, then emit/upload the usual publication result.
No deployment credentials enter the build worker, manifest or dispatcher.

Version 2 publication results retain the existing source/run/target fields plus
this evidence. Completion validates final worker success, including post actions.
Worker dispatch revalidates the version 5 request's complete conditional binding
against the accepted record; altered fields and downgraded requests cannot dispatch.
For a generic Linux pool, recovery accepts exactly one Linux X64 or ARM64 result
artifact from the authenticated selected worker. Explicit platforms keep their
architecture restriction; competing result artifacts require reconciliation.
The dispatcher then reads only the configured HTTPS inventory, without following
redirects, and requires its digest, revision and exact due-page coverage to match.
An unrelated HTTP 200, cached inventory or successful build is not confirmation.
CDN confirmation has a persisted ten-minute window; expiry holds the reservation
for operator reconciliation. Verified ordinary publication can cover due entries
without another release. Publication acknowledgments lost in transit are
reconciled from the same selected run and inventory.

## Administration and setup

Connect the console to the same schedule owner using private server configuration:

```json
{"publication":{"queueConfigFile":"/secure/sluicework/queue.json","mode":"sqlite"}}
```

For the workstation/serverless arrangement, choose `mode: "dynamodb"` and supply
the existing private table and region explicitly. The console uses its authorized
AWS execution identity to control that store; it does not start another scheduler.
Keep these values and the App key in private deployment configuration. An
always-on installation uses the dispatcher SQLite file with mode 600. Do not
point independent active databases at the same publication target.

Open **Jobs → Publications**. Administrators configure targets; operators may
pause and reconcile. New targets start paused and require enrollment. Refresh
the authenticated index, then establish confirmed coverage from an authenticated
publication's verified live inventory. Past dates alone prove nothing. Integrate
the version 2 receipt in an ordinary approved publication to establish that
baseline; existing version 1 receipts do not claim content coverage.

Review dry-run due/upcoming state, accepted source/age, outstanding count, selected
workflow/run and retry history. Enable real admissions only after the non-production
test cases below pass. Pause stops new executions, including pending retries;
already selected publishers must finish or be reconciled. Default automatic
execution is capped at three attempts, with five- then fifteen-minute delays,
only after positively known safe failures. Explicit cancellation stops automatic
execution. Assigned failed/unknown publishers never automatically retry.

The admin's **Retry known failure** explicitly requests another attempt through
the same release and source, after checking the original outcome; it does not
renew the automatic retry budget. Deliberate branch rollback is a separate
administrator action that pauses admissions and requires fresh index/live
reconciliation. Neither operation releases an uncertain writer.

## Backup, restore and qualification

Normal `sluicework backup` includes a checksum-bound private publication export
when the server has a publication connection. Restore pauses embedded targets
and stages external-owner state as `publication-state.restore.json`; it never
writes into a live external table automatically. Separate commands work in both
deployment modes:

```sh
sluicework publication backup --config /secure/sluicework/server.json --file /secure/backups/publication.json
sluicework publication restore --config /secure/sluicework/server.json --file /secure/backups/publication.json
```

Restore requires an empty publication store. Stop the old owner before migration,
preserve outstanding attempts, and reconcile source, current live inventory and
any publishers before enabling the replacement. Exports contain private metadata
and must remain outside public source/artifacts.
Confirmed state retains the selected publisher's operation key, run and artifact
evidence even when the timetable is empty. Recovery resolves scheduled publishers
by that intent-specific key and reauthenticates the run, receipt, bundle and live
inventory. Older snapshots can recover the key from archived confirmed attempts;
ordinary publication continues to use its existing source key. Reconciliation
does not dispatch another publication or enable a restored target.

### Restoring a handoff before queue admission

If the selected coordinator finished before its build was admitted, or its
verified build finished before the publisher was admitted, keep both dispatchers
stopped. **Reconcile live coverage** alone cannot infer an unattempted POST.
Locate the exact successful coordinator run that produced the pending request.
For a build, use the original App-dispatched release coordinator. For a
publisher, use the run that uploaded the publication request as `parentRunId`.
If the approved `sluicework-complete.yml` callback enqueues directly, this is
the App callback itself.

When the callback dispatches a **separate publication coordinator** with its
workflow token, add two fields to the plan below. Set `completionRunId` to
the App-dispatched callback run ID and `completionDispatchRef` to a private
evidence reference. Independently match the callback's dispatch result to
the exact publication coordinator run ID and upstream build before attesting.
Keep the receipt private. If this link cannot be established, stop recovery.
Omit both fields for builds and direct callbacks.

Sluicework verifies the callback workflow ID, App, source, branch, repository,
successful first attempt and timing. The downstream coordinator must be the
approved workflow dispatched by GitHub Actions during that callback. The bot
account is shared across workflows. The dispatch reference is an operator
attestation because the bot identity cannot establish the caller.

Use the following procedure only with **positive independent evidence** that
the old owner never attempted this worker dispatch. For example, retain a
cutover record showing the sole dispatcher stopped before the coordinator
finished, remained stopped, and no other owner had dispatch authority.
Review any other writers, fence late workers and check publication effects.
An empty queue, missing receipt or empty workflow list cannot establish this.
If there is uncertainty, recover the original queue and
[reconcile the writer](publication-reconciliation.md) instead.

On a trusted operator host create a private file (mode 0600) like this
synthetic example. Use the **restored** target revision, the original release
and last intent, and the pending request artifact's ID and GitHub archive
digest. The request UUID is inside that artifact. Keep the three evidence
references and supporting records private.

```json
{
  "version": 1,
  "backend": "example-backend",
  "store": "sqlite:/secure/example/queue.db:app:101:installation:202",
  "targetKey": "7:site",
  "revision": 1,
  "releaseId": "00000000-0000-4000-8000-000000000001",
  "intentId": "00000000-0000-4000-8000-000000000002",
  "sourceSha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "parentRunId": 301,
  "requestId": "00000000-0000-4000-8000-000000000003",
  "artifactId": 401,
  "artifactDigest": "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  "neverDispatched": true,
  "dispatchEvidenceRef": "cutover-1",
  "writersFencedRef": "writers-1",
  "effectsReviewedRef": "effects-1"
}
```

```sh
sluicework github-queue-reconcile --config /secure/example/queue.json \
  --reserve-handoff --resolution /secure/example/handoff.json --apply
```

For SQLite use the exact absolute dispatcher state file after `sqlite:`.
For DynamoDB use `dynamodb:ACCOUNT:REGION:TABLE:app:APP_ID:installation:INSTALLATION_ID`
and add `--table TABLE --region REGION --app-key-secret-arn SECRET_ARN`.

The evidence references are operator attestations. Sluicework separately
authenticates the original App-selected run, policy, artifact, pending check
and upstream verification. Conflicting receipts, workers, incomplete listings
and existing reservations veto recovery. The queue lease and target revision
guard a single insert. Keep the returned audit digest with the plan and
operator identity. This step neither enables the target nor dispatches a
worker. If already reserved, inspect the existing record instead of submitting
a new handoff. Continue with the paused reconciliation below.

### Resuming a held worker

Restore the corresponding queue records with the publication backup while
the previous owner is stopped. A paused, dry-run or unreconciled target holds
conditional builds and publishers even after a preflight retry becomes due.
A run discovered during the hold remains eligible for discovery. The queue
checks the target revision atomically with admission and again when recording
that a dispatch POST may happen. A later pause cannot revoke a POST already
authorized at that boundary. Keep observing the exact attempt.

1. While paused, select **Reconcile live coverage**. For an outstanding release,
   the dispatcher authenticates the coordinator and checks the exact queued
   worker against its release, intent, source and upstream build where applicable.
   Only an unassigned request or proven preflight can take this recovery path.
   Missing records, unknown POST outcomes and assigned workers require their
   normal outcome reconciliation. Never reconstruct them from an empty run list.
2. Verify the previous publisher receipt and live inventory are still available.
   Reconciliation checks them against the current source. A successful check
   leaves the same release and intent paused. It does not confirm new coverage
   for the outstanding release or reset the worker retry deadline.
3. Review the latest revision, then explicitly enable the target with dry run
   off. The queue revalidates the worker before dispatch. Do not submit a
   duplicate coordinator or clear the reservation.

SQLite uses the existing shared database. Before upgrading a DynamoDB
dispatcher, update the queue role using the reviewed service template.
It adds [DynamoDB transaction condition checks](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/transaction-apis-iam.html)
on publication keys in the queue table. An unavailable transaction cannot
authorize a worker. No schema migration is required.

Synthetic Go/Node fixtures cover idle weeks, coalescing, concurrent evaluators,
lost responses, retries, cancellation, expiry, index validation, timezone rules,
artifact identity, large atomic DynamoDB snapshots and paused restores. Linux
CI installs checksum-pinned Hugo for the real metadata-only fixtures. A receiving
site must still run a non-production end-to-end trial with its existing bundle
verification, protected publication and CDN. Exercise no-op, due release, stale
source, failed deployment, ambiguous dispatch and restart before production.
Rollback of this feature pauses new scheduled admissions while retaining the
timetable, ledger and outstanding publisher reservations. Ordinary approved
builds remain available.


The receiving organization owns the remaining non-production trial. Use the
[qualification checklist](conditional-publication-qualification.md) for evidence,
error injection, visual UI review and sign-off. The receiving organization reported
desktop and mobile browser checks passing on synthetic data at `9eb4516`.
The live restore and resume checks remain required before enablement.
