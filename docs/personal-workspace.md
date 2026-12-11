# Personal chats and repository tasks on a Mac

Use `sluicework personal-agent workspace` for local chats and explicitly approved
repository automations with your own ChatGPT plan. It launches the official
Codex CLI in a separate Sluicework-owned profile. This is a terminal interface;
it does not add subscription credentials or execution controls to the shared
Sluicework server. The existing text-only [personal agent](personal-agent.md)
remains available separately.

## Sign in and chat

The initial adapter is qualified with **Codex CLI 0.175.0**. Other versions fail
closed until reviewed; install the official CLI and check `codex --version`.
Run as your ordinary logged-in Mac user, without sudo:

```sh
sluicework personal-agent workspace login --account personal
sluicework personal-agent workspace chat
```

Complete the browser sign-in yourself. ChatGPT account/workspace eligibility and
plan allowance apply. There is no API-key billing fallback. This does not import
ChatGPT conversations or web scheduled tasks. Interactive chats start in a
private scratch directory with a read-only sandbox and on-request approvals.
Use `chat --cwd /path/to/project` to choose an ad-hoc conversation's context.

For another account, use `login --account work`. `accounts` lists the labels;
`select --account personal` switches back. Adding or selecting an account pauses
the scheduler. Tasks remain bound to their original user/workspace and only run
when that account is selected. No automatic account rotation is performed.
Reauthorizing a label as a different user/workspace is rejected before replacing
its credentials. Account selection is not a way to increase plan allowance.

## Prepare and approve a task

Keep task definitions in a private companion directory, never in public source.
Create a mode-600 JSON file with these fields (choose a future expiry):

```json
{
  "id": "hourly-review",
  "name": "Scoped website review",
  "account": "personal",
  "repository": "example-org/site",
  "branch": "main",
  "prompt": "Follow AGENTS.md. Review only the approved existing-listing cohort. Stop after a report and, only when warranted, a pull request. Do not merge or deploy.",
  "cron": "0 * * * *",
  "timezone": "America/Winnipeg",
  "timeoutMinutes": 50,
  "expires": "2027-03-31T00:00:00Z",
  "webSearch": true,
  "allowPR": true
}
```

Choose a future expiry within one year.
An optional `model` chooses an exact model; when omitted, official Codex selects
its default for the signed-in account. Review this usage choice before approval.

```sh
chmod 600 /secure/personal/hourly-review.json
sluicework personal-agent workspace prepare --file /secure/personal/hourly-review.json
sluicework personal-agent workspace preview --task hourly-review
sluicework personal-agent workspace approve --task hourly-review
sluicework personal-agent workspace install-service
sluicework personal-agent workspace resume
```

Approval requires your interactive terminal and binds the exact definition and
account identity. Preparation never approves or enables execution. Changes to a
proposal do not alter an existing approval. Review and approve edits again.

## Execution and permissions

Each due occurrence gets a fresh conversation, a shallow current-`main` checkout
and immutable `scheduled_for` UTC metadata, including its intended local offset.
The prompt uses that occurrence even if checkout or execution is delayed. Recent
reports from the same task are supplied as untrusted historical context.

Repository tasks use the workspace-write sandbox, network access and no
interactive approval escalation. Unavailable permissions cause a failure rather
than bypassing the sandbox. GitHub checkout and explicit publication use the OS user's existing GitHub
CLI authentication; configure it before approving a task. Repository scope,
research scope and the prohibition on merge/deploy are workflow instructions,
not a separately scoped GitHub token. Use a dedicated repository-scoped credential
or isolated OS account when a hard credential boundary is required.
Supported build tools receive two-thread parallelism preferences (`GOMAXPROCS`,
`CARGO_BUILD_JOBS`, `MAKEFLAGS`); these are not a hard CPU or RAM limit. The login
service uses macOS's background process class.

Only a validated no-change run removes its checkout. Failed, blocked and
publication-pending runs retain their checkout, private report and bounded log
under `~/.local/share/sluicework/personal-workspace/runs`. A zero Codex exit status
alone does not mark research or publication successful. `workspace status` shows
recent run states and their separate publication phases. Older receipts are
labelled as having an unverified outcome; deleted legacy checkouts cannot be
recovered by rerunning Git.

### Retry publication without repeating research

The agent prepares edits and proposed PR text instead of attempting sandboxed
Git writes. Sluicework snapshots a private patch against the original main
revision using a separate trusted Git index. It does not execute Git hooks,
filters or commands from the model's checkout. Review the report, required checks,
exact diff and public PR text before publishing:

```sh
sluicework personal-agent workspace retry-publication --run EXACT_OCCURRENCE
sluicework personal-agent workspace retry-publication --run EXACT_OCCURRENCE --apply
```

The first command only previews. The second requires `publish` in your interactive
terminal and binds that preview to the task approval, signed-in account, source
revision and patch hash. It uses your existing GitHub CLI sign-in to create an
opaque branch and a **draft** PR. Research, model execution and validation are not
rerun. No merge or deployment is performed. Review public text for confidential
information; a draft PR is visible to everyone with repository access.

Retries first check all PR states and the exact remote branch. A matching PR is
recovered; conflicting or ambiguous responses stop the operation. Push and PR
intent are persisted before network writes. A lost PR response followed by an
empty listing remains uncertain and cannot authorize another POST. Retry after
the original PR becomes visible. A missing uncertain push, deleted branch or
conflicting PR requires manual reconciliation, never a force overwrite.

If main advanced, revalidate the retained changes and prepare a new reviewed
publication; this command does not silently rebase or reuse stale checks. Changes
to account identity, task approval or the patch invalidate the preview. Small
regular-file edits are supported (up to 128 paths and an 8 MiB patch); symlinks,
submodules and unsupported paths require manual review. Retained work stays
private until you explicitly publish it. Inspect and remove old retained runs
when no longer needed. No run output is uploaded to the shared Sluicework server.

There is one execution at a time, including ad-hoc chat. A busy interval or an
asleep/offline Mac misses its occurrence; there is no catch-up burst. Repeated
daylight-saving hours execute once per local slot. A durable receipt is created
before starting work; a crash never automatically reruns the same occurrence.
Any execution failure pauses scheduling for inspection. Pause/revoke/account
changes cancel active work within the normal shutdown deadline. A failed or
interrupted task may already have opened a PR; inspect its private report/log
and GitHub before explicitly scheduling more work.
A publication-pending outcome leaves future occurrences enabled, without retrying
that publication. Blocked, failed and interrupted outcomes pause schedules.
An occurrence missing its terminal receipt blocks later scheduling too. Stop any
leftover processes and review its GitHub effects, then use
`workspace acknowledge --run EXACT_OCCURRENCE` in your terminal to record that
review before resuming future occurrences. The occurrence is never retried.

The login LaunchAgent checks each minute while you are logged in. The Mac must
be awake: this setup does not change sleep, wake, power or CI capacity settings.
Task deadlines are 1–55 minutes. Approval expiry, account identity, pause state
and one-run-per-occurrence protections apply across service restarts.

## Controls and privacy

```sh
sluicework personal-agent workspace status
sluicework personal-agent workspace tasks
sluicework personal-agent workspace pause
sluicework personal-agent workspace revoke --task hourly-review
sluicework personal-agent workspace sign-out --account personal
```

Use `--dir /absolute/private/path` consistently for another workspace. The default
root is mode 0700, and state, proposals and credentials are owner-only files.
Tokens remain in the official client's dedicated profile; Sluicework reads only
identity metadata to detect a changed user/workspace. It never reads/copies the
authentication from your ordinary Codex or desktop-app profile.

Other programs under the **same OS login**, including native CI jobs, share that
user's authority. Root/admin privileges are outside this boundary. There is no
remote control API, public listener or shared subscription pool. Keep this OS
account trusted. Manage allowance at [ChatGPT Usage](https://chatgpt.com/settings/usage).
Subscription sign-in follows [official Codex authentication](https://developers.openai.com/codex/auth);
automation uses [Codex non-interactive mode](https://developers.openai.com/codex/noninteractive).
