# Conditional publication qualification

Status: **restore and resume qualification pending**.
Keep the feature disabled and PR #23 draft until the applicable gates below pass.
Automated fixtures do not establish publication or CDN behavior for a real site.

## Approved receiving-site setup

Use a receiving-organization-owned repository, non-production publisher environment
and CDN target. The receiving organization runs this trial; this guide does not
authorize production writes, credential changes or infrastructure deployment.
Keep account, environment, domain, App and backend identifiers in its private
configuration/report. Public feedback should use sanitized names and commit IDs.

Record the Sluicework commit, vendored adapter revision, reviewed repository policy
hash, pinned Hugo executable and timezone-data version. Use the site's existing
bundle verification, protected publisher, scoped OIDC role and concurrency guard.
Keep credentials in the protected publication job. Retain one dispatcher owner
and one active publication path for the target.

Enroll the target **paused**, with **dry run enabled**. Use stable synthetic article
IDs and an approved non-production branch policy. Include ordinary pages,
`_index.md` and `_index.html` branch bundles, an unlisted renderable page, a future
article, an expiring article and an empty timetable. The site must explicitly
permit HTML content if that fixture is included. Do not change production's
content security policy for a test.

## Site and dispatcher checks

| Scenario | Required evidence |
| --- | --- |
| Enrollment | The authenticated complete manifest matches the protected source and policy. Past dates alone do not establish live coverage or enable the target. |
| Metadata-only refresh | Exact workflow/run/attempt, artifact ID and ZIP digest are authenticated. No site content, image library or production publisher runs. |
| Idle/no-op | After enrollment and coverage reconciliation, no due entry creates a build or publication. Existing health/discovery traffic remains independent. |
| Due release | One durable release and correlated coordinator run are selected. A fresh post-boundary render includes exactly the eligible pages. |
| Verified publication | Existing bundle checks authenticate the selected worker, source/workflow revisions, artifact identity and digest before credentials. The publisher writes the verified files. Final worker success includes post actions. |
| CDN confirmation | The configured HTTPS inventory's digest, source and due-page coverage match the selected publication. Cached or unrelated HTTP 200 responses do not confirm it. |
| Preflight GET/approval failure | Zero workflow-dispatch POSTs. The same versioned intent waits for revalidation and preserves provider backoff without consuming another execution attempt. Recovery rechecks policy and protected source. |
| Lost POST response/restart | Persisted `post-possible` or legacy intents retain uncertainty and their reservations. Empty run listings cannot authorize a second dispatch. Recovery authenticates the exact returned/discovered run. |
| Source movement | Superseded source or artifact evidence is rejected before production writes. Revalidation does not reuse a stale manifest or pre-boundary bundle. |
| Known safe build failure | At most three automatic execution attempts, with the existing five-/fifteen-minute waits. Preflight retries do not create a fresh execution identity. |
| Explicit cancellation | Automatic execution stops. No replacement publication is inferred from cancellation. |
| Failed/unknown publisher | An assigned publisher's unknown effects remain reserved for operator reconciliation. Preserve successful build verification separately from publication failure. |
| Stale CDN inventory | The original ten-minute confirmation deadline survives restart; expiry does not release an uncertain publisher. |
| Pause race | Pausing during coordinator preparation prevents its POST. Pending retries stay paused; selected writers finish or require reconciliation. |
| Backup/restore | Both storage modes restore paused. The scheduled publisher's intent-specific operation key, exact worker and artifact evidence survive, including empty timetables. No restored target automatically publishes. |

Inject failures only through disposable fixtures or receiving-site-approved test
controls. Do not induce production outages. Record dispatch POST counts, immutable
release/intent IDs, original deadlines, selected runs, verified artifact digests
and final live-inventory evidence in the private report.

## Visual UI review

Review **Jobs → Publications** on desktop and a narrow/mobile viewport, using
synthetic data. The receiving organization reported all 24 browser checks passing
at `9eb4516` with synthetic responses. Screenshots remain private.

A reviewer reported a synthetic Chrome Beta review of `402e6e4` at 1366 × 900,
375 × 760 and 320 × 760. Defaults, enablement guards, coordinator wording,
operator controls and disabled rollback/retry cases passed. That review found
an offscreen conflict alert, horizontally overflowing Jobs tabs and lost focus
on dialog dismissal. The follow-up has DOM regressions for alert focus, edit
retention, explicit revision reload and opener focus, plus wrapping tabs.
DOM fixtures do not establish pixel layout or replace the browser retest below.

- At all three widths, scroll to the rollback section and submit a stale
  revision. The alert must be revealed beneath the sticky dialog header and
  receive keyboard focus. Keep entered fields, SHA and expanded section intact.
  A repeated failure must reveal/focus the message again.
- Use **Reload current target (discard edits)** deliberately. It must fetch
  the latest revision/settings without a write, clearly report discarded edits,
  and use that revision on a subsequent save. Failed reloads preserve edits and
  leave the reload path available.
- At 375 and 320 px, select Publications and confirm document width stays within
  the viewport. Jobs tabs may wrap; reach every button with the keyboard.
- Open Add publication target and Configure, then dismiss via Escape, header X
  and footer Close. Focus must return to the invoking button. Repeat after an
  error and with keyboard-only navigation.

- Disconnected and empty states explain the schedule owner and paused enrollment.
- New targets default to paused/dry run; enrollment cannot be enabled without
  authenticated index and live coverage reconciliation.
- Timezone, accepted-source age, due eligibility, outstanding count, dry-run,
  preflight wait and reconciliation blockers are readable without horizontal
  overflow. Open the editor and verify scrolling and keyboard focus.
- The run link is labeled as the **release coordinator**. Its run ID is not
  presented as proof that a deployment worker ran or publication succeeded.
- Operators can read, pause and reconcile. Configuration, metadata refresh,
  deliberate rollback and manual retry remain administrator-only.
- Stale revisions produce a conflict and prompt refresh. Unsafe retry/rollback
  controls stay disabled, and server authorization independently enforces this.
- Capture desktop/mobile screenshots using synthetic repository/backend values.
  Never publish private timetables, infrastructure details, credentials or real
  operational screenshots in the upstream PR.

## Restored worker dispatch gate

Repeat on SQLite and the isolated DynamoDB stack with the updated queue role.
Keep the original dispatcher stopped throughout recovery.

1. Back up an accepted scheduled publisher after a controlled preflight GET
   failure. Retain the matching queue records and evidence of zero POSTs.
2. Restore and tick beyond the retry deadline. Check for zero dispatches, no
   new allocation, the same release and intent, and no new POST boundary.
3. Verify stale inventory or a stale editor revision prevents reconciliation.
   With valid prior coverage, reconcile explicitly. Confirm another tick still
   makes no POST. Repeat with dry run enabled.
4. Pause during worker preflight, including a target revision change immediately
   before the queue write. Confirm no POST and no uncertain dispatch.
5. Enable explicitly, restart and repeat ticks. Require exactly one selected
   worker dispatch with the original binding and verified artifact handoff.
   Separately restore an uncertain or assigned worker and confirm it retains
   its reservation without a replacement.

### Before worker admission

Repeat at both boundaries, first with the completed release coordinator and
no accepted build, then with a successful verified build and completed
publication coordinator but no accepted publisher. Stop the sole dispatcher
before each handoff completes and retain positive cutover evidence.
Verify an ordinary reconciliation stays blocked. Follow the
[private reservation procedure](conditional-publication.md#restoring-a-handoff-before-queue-admission).
For a separate publisher coordinator retain the App callback dispatch receipt,
verify its returned run ID matches the bot coordinator and include both
completion fields. Reject a substituted root actor, callback, bot or workflow.
Reject missing attestations, stale plans, conflicting writers, prior receipts
and mismatched artifacts. Verify no GitHub writes during reservation and
exactly one held request after restart. Reconcile prior live inventory while
paused, explicitly enable and require exactly one dispatch after duplicate
ticks. Preserve the original release and intent through final verification.

## Sign-off

Record pass/fail and a concrete blocker for each row, relevant source/adapter
commits and redacted run/evidence references. Confirm both SQLite and serverless
operation as applicable; do not treat a local mocked backend as a deployed trial.
Keep live activation and merge gates pending for any unverified scenario.
Rollback pauses new conditional admissions while retaining the timetable,
coverage ledger and outstanding publisher reservations. Follow the existing
hosted publication path only after reconciling its target ownership.
