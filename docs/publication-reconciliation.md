# Publication preflight and operator reconciliation

A failed read before a dispatch POST is not evidence that GitHub accepted a
publisher. The dispatcher now distinguishes that case from uncertain execution.
No change of queue state alone proves what happened in production.

## Dispatch boundary and automatic recovery

New attempts use dispatch protocol 1. The durable `preflight` phase is saved
before any remote preparation; the adapter saves `post-possible` immediately
before issuing the workflow-dispatch POST. A crash with `preflight` still recorded
is recoverable because the POST barrier was never crossed. A crash at or after
that barrier remains uncertain, including when the POST response was lost.
Older attempts without phase evidence retain their existing reservation.

A live preflight failure returns an explicit `NotAttemptedError`. The scheduler
clears only the proved unattempted intent, preserves the accepted source and
capacity deadlines, and schedules a retry after at least one minute or the
provider's later `RetryAt`. Source, parent run/attempt, trusted workflow,
current ref, original check and immutable artifact identity/digest are checked
again before an eventual POST. A rejection fails the request without dispatch.
Provider backoff is stored separately under the queue lease in SQLite/DynamoDB,
so cold starts cannot bypass it. Read failures do not poison target ownership
or stop unrelated eligible publications, except for global provider backoff.

An active Spot claim retains its capacity window and cleanup obligations.
Released capacity with no dispatch attempt does not reserve a publication target.
An empty run listing, expired observation window or terminated VM never proves
that a possibly accepted POST is safe to repeat. Paginated run authentication,
returned run IDs and ambiguous-match safeguards remain in effect.

## Inspect a blocked record

Use a trusted host, the matching dispatcher binary and its private companion
configuration. This command is not exposed through the read-only status console.
Local use requires the service account's private queue files; serverless use
requires an explicitly selected AWS identity with queue/secret/fleet access.
The operator's OS identity and, for DynamoDB, STS caller ARN are audited.

```sh
umask 077
sluicework github-queue-reconcile \
  --config /secure/sluicework/github-queue.json \
  --request-key '7:publication:website:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:release-operation' \
  > /secure/sluicework/resolution-proposal.json
```

For a serverless queue, add `--table QUEUE_TABLE --region QUEUE_REGION`.
Use your private deployment's actual values and AWS profile; do not publish them.
Inspection only reads an existing store and needs no GitHub App key. It returns
an exact store/backend/request/source/target/attempt/allocation binding, a digest,
a new resolution ID and expected record version. Keep these unchanged.

Inspect the selected run, any recovered matches, workflow cancellations and
actual production revision/resource versions. A failed step or a guest shutdown
does not establish that nothing was published. If the record changes, inspect
again rather than editing its version or bypassing a conflict.

## Supported resolutions

Fill the proposal with one of these modes and a private, bounded
`productionEffectsRef` incident/change reference. References are identifiers,
not raw logs, credentials, policy documents or customer data.

**`terminal-worker`**: set `verifiedRunId` to the exact selected terminal worker.
The dispatcher reauthenticates the run, repository, workflow, source, attempt and
job history. Unknown/active workers, ambiguous or incomplete discovery and
missing job history are rejected. The original GitHub result is preserved;
completion still uses the existing authenticated artifact-verification flow.
The production-effects reference records the operator's review, not an assertion
that a failed job performed no writes.

**`external-fence`**: use this only when the worker cannot be safely recovered.
It abandons the original request; it does not retry it or claim publication
success. Before applying:

1. Stop/quiesce known workers and cancel their runs. Keep a durable execution
   and production-authority fence against every possible late-starting worker,
   including already issued sessions and existing connections.
2. Disable the old worker workflow manually. Retire it from trusted dispatcher
   configuration and configure a **different** reviewed worker/credential path
   for successors of that target. Keep the original coordinator identity.
3. Revoke the old path's production authority permanently. A terminated VM,
   empty listing or time-based assumption is insufficient. Inspect and reconcile
   any partial production effects.
4. Enable the status callback below. Set `disabledWorkflowId`,
   `workersQuiescedRef`, `credentialFenceRef`, `productionEffectsRef` and
   `permanentFenceAcknowledged: true` in the proposal. The first is verified
   against GitHub; the references and acknowledgment are explicit operator
   attestations. The dispatcher cannot verify arbitrary cloud/DB revocations.
   Never re-enable that old path after using this resolution.

Apply the prepared file explicitly:

```sh
sluicework github-queue-reconcile \
  --config /secure/sluicework/github-queue.json \
  --resolution /secure/sluicework/resolution-proposal.json --apply
```

DynamoDB apply also requires `--table`, `--region` and
`--app-key-secret-arn APP_KEY_SECRET_ARN`. It reads the existing private key;
it creates no credentials, permissions, instances or workflows. If necessary,
it positively retires the exact bound Spot allocation through the configured
fleet before releasing the target.

The command acquires the same queue lease, checks the expected version and
persists a pending audit/fence **before** external verification. Background ticks
leave that fence intact. Retry the same unchanged file, as the same operator,
when evidence or cleanup becomes available; retries are idempotent. Conflicting
or newly active records are rejected before finalization. A completed audit is
saved atomically with the final result. Its private evidence is redacted from
GitHub receipts and the status API. Unresolved publications and audited records
are retained without DynamoDB TTL expiry; archive private evidence under your
organization's retention policy rather than deleting an unresolved fence.
Run the updated dispatcher and operator command together; do not downgrade a
dispatcher while a version-bound resolution is pending.

## Original GitHub check reporting without polling

The durable view and App-owned `Sluicework queue` check use the shared
`publication_reserved` model: target, blocking request/run link, reason,
reservation timestamp/age and the appropriate waiting/operator action.

GitHub only allows the creating App to modify a check run. The original check
is owned by GitHub Actions, so a dispatcher installation token cannot patch it.
To update it, vendor `publication-status.mjs` and `publication-status-cli.mjs`
beside `github-api.mjs`; install the reviewed
[`publication-status.yml.example`](../integrations/github-actions/priority/publication-status.yml.example)
as `.github/workflows/sluicework-publication-status.yml`. Set
`statusWorkflow: "sluicework-publication-status.yml"` on the private coordinator
configuration and deploy that configuration with the updated dispatcher.

This short callback runs only on semantic state/reservation changes, with a
one-minute send limit. An unchanged wait never schedules hosted polling jobs.
Ambiguous delivery of a status-only callback may retry; its authenticated writes
are idempotent and cannot dispatch a publisher or release a target. It runs on
the protected default branch, authenticates the current App receipt and original
check, and uses its own repository `GITHUB_TOKEN` solely for check reporting.
Obsolete callbacks are no-ops; normal terminal verification stays with completion.
An externally fenced abandonment closes the original check as cancelled.
An App-attested failed request with no selected attempt closes as failure through
the same callback. This covers rejection of stale requests after an old workflow
is retired, without requiring expired worker artifacts or reporting success.
Selected-worker results still use normal authenticated completion and artifact
verification. Integrations without the callback retain their completion route.

Existing integrations continue to show blocker details on the App-owned queue
check until they opt into this callback. They do not need new credentials or a
long-running coordinator. No live records or repositories are reconciled merely
by installing this code.

[GitHub check-run API](https://docs.github.com/en/rest/checks/runs#update-a-check-run)
