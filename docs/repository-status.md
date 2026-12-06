# Repository status and queue explanations

Open **Repository status** in the main admin. Cluster members can read it;
worker credentials cannot. It lists explicitly connected GitHub repositories,
checks for each current default-branch revision, recent workflow runs and the
latest GitHub deployment reported for each environment. A green build does not
imply a successful deployment. Workflows that publish without creating GitHub
Deployment records show an explicit absence of deployment evidence.

## Why work is waiting

The priority queue uses the scheduler's existing precedence: high priority,
then low priority, then creation time and request ID. Running work continues;
separate pools can execute concurrently. Position is precedence, not an ETA.
The page shows the accepted runner tier, recorded deadline, earlier waiting
requests in that pool and any publication holding the same deployment target.

Reasons distinguish capacity waits, Spot startup, uncertain dispatch,
cancellation reconciliation, interruption reconciliation, target reservations,
pending completion and cleanup. A PR build is labelled as validation; it does
not become eligible for deployment merely by reaching the front of the queue.
Unknown publication outcomes retain their reservations. There are no controls
for bypassing trust checks, rerunning uncertain work or overriding placement.

The local admin reads recent App-owned queue receipts on GitHub. This is a
**partial view**, including when it finds no requests. Recent source revisions
cannot establish the full durable queue. For the serverless deployment, use
the optional dispatcher console below for its durable request snapshot. Existing
always-on dispatchers keep their current SQLite scheduler and local admin;
authenticated SQLite queue attachment is not part of this interface.

## Optional serverless console with GitHub sign-in

`infrastructure/priority-queue/service.json` adds a separate HTTP API and read-only
Lambda, disabled by default. It uses the same versioned dispatcher ZIP and queue
configuration. It never creates an engine, acquires a lease or dispatches work.
Its AWS role can query the active-request index and strongly read only
`request:*` records, not fleet state or runner grants. It cannot write the queue,
invoke the dispatcher or control EC2. Web traffic has its own concurrency limit
and cannot consume the scheduler's reserved invocation.

1. Build assets and the matching ZIP with
   `bash scripts/build-queue-lambda.sh /tmp/sluicework-status-release`.
   Install web dependencies with `npm ci --prefix web` first. Upload/version the
   artifact through your existing private deployment process.
2. Create a **dedicated GitHub OAuth App** for status identity. This is separate
   from the installation App used by the dispatcher. Do not reuse an OAuth
   client that has requested repository or organization scopes. No scopes are
   requested for status sign-in. Store its raw client secret in Secrets Manager.
3. Set `StatusConsoleEnabled=true`, `StatusOAuthClientId`,
   `StatusOAuthSecretArn` and `StatusGitHubUserIds` on the service stack.
   The last parameter is a comma-separated list of numeric GitHub account IDs,
   such as `123,456`, approved to view **every** configured repository. A GitHub
   login or organization membership by itself grants no console access.
4. Set the OAuth App homepage to stack output `StatusConsoleUrl` and its exact
   authorization callback to `StatusOAuthCallbackUrl` (`/auth/callback`). Until
   configured, sign-in fails closed. This step does not change repository access
   or create accounts. Confirm an allowed and an unlisted account before rollout.

The repository installation App needs Actions, Checks, Contents and Metadata
read access for status reads. Optional Deployments read enables environment
records; its absence leaves CI usable and shows a permission hint. Status mints
separate repository-scoped **read-only** installation tokens. The HTTP function
can read the existing App key, so protect its code, role and secret permissions
as carefully as the dispatcher. It does not receive any build or deployment
credentials. Customer-specific IDs, OAuth settings and secrets belong in private
configuration, never the public checkout.

GitHub's authorization-code flow uses state and PKCE. The server verifies the
returned user ID against the allowlist and discards the temporary user token.
An encrypted, Secure, HttpOnly, SameSite=Lax cookie expires after one hour;
tokens are not stored in browser storage. Revoked IDs are denied on the next
request after function configuration is refreshed. Secret reads are cached for
at most 15 minutes; rotating the OAuth secret also invalidates older sessions.
Sign-out requires a same-origin POST. Repository data requires a valid session;
only generic static assets and sign-in endpoints are public. Callback parameters,
provider response bodies and credentials are not logged. API access logging is
not enabled; do not add raw request/query logging to OAuth callbacks.

## Freshness, limits and rollout

Browser refresh runs once a minute while visible. GitHub snapshots are cached
for two minutes; durable queue reads for ten seconds. Provider backoff remains
binding. Repository failures preserve labelled last-known data and do not hide
healthy repositories. Incomplete check sets do not report CI success. GitHub
history is bounded to recent runs and environments; truncated data is labelled.
The durable reader caps a snapshot at 1,000 requests and reports incomplete
reads. The index is eventually consistent, so even a complete read is a snapshot,
not a dispatch guarantee. Repository status never changes routing or job state.

The HTTP API is throttled and the web Lambda has ten reserved execution slots,
matching the API's admitted burst. Browser assets load in parallel, so one slot
can reject a required script or stylesheet while another request is running.
The web reservation is independent of the scheduler's reserved execution slot.
It adds request, Lambda, DynamoDB, log and secret-read usage when enabled; it
creates no EC2 capacity. Deploy and verify it in a test environment first. Check
unauthenticated/denied access, queue precedence, a reserved publication target,
an ambiguous dispatch, provider backoff and stale data. Confirm dispatcher
heartbeats and accepted jobs continue while refreshing the page. Disable
`StatusConsoleEnabled` to remove the web resources without altering the queue
or scheduler.

[GitHub OAuth web flow](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps)

## Synthetic previews

[Desktop priority queue](images/repository-status-desktop.png) ·
[390-pixel queue layout](images/repository-status-mobile.png).
These previews contain synthetic repositories and requests.
