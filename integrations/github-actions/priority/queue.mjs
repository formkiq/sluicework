// Vendored from Sluicework. No GitHub App key or inbound workstation URL in CI.
import { randomUUID, createHash } from 'node:crypto'
import { appendFileSync, writeFileSync } from 'node:fs'
import { isDeepStrictEqual } from 'node:util'
const sha = (v) => typeof v === 'string' && /^[a-f0-9]{40}$/.test(v)
const positive = (v) => Number.isSafeInteger(v) && v > 0
const uuid = (v) =>
  typeof v === 'string' && /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(v)
const branch = (v) => typeof v === 'string' && /^[A-Za-z0-9_./-]+$/.test(v) && !v.includes('..') && !v.startsWith('/')
function requireThat(value, message) {
  if (!value) throw new Error(message)
}
export function allowedBuildBranch(policy, name) {
  const extra = policy.additionalBranches || []
  requireThat(Array.isArray(extra) && extra.length <= 32 &&
    extra.every((b) => branch(b) && b !== policy.defaultBranch) &&
    new Set(extra).size === extra.length, 'Invalid additional build branches')
  return name === policy.defaultBranch || extra.includes(name)
}
export function queueOptions(env, defaults) {
  const p = env.SLUICEWORK_ROUTING ? JSON.parse(env.SLUICEWORK_ROUTING) : defaults
  if (p?.version !== 3) return null
  requireThat(
    Object.keys(p).sort().join(',') ===
      'fallbackQueueMinutes,fallbackRunner,machineLabel,placement,platform,priority,queueMinutes,version' &&
      ['high', 'low'].includes(p.priority) &&
      (p.priority === 'high' ? [5, 15].includes(p.queueMinutes) : p.queueMinutes === 60) &&
      Number.isInteger(p.fallbackQueueMinutes) &&
      p.fallbackQueueMinutes >= 1 &&
      p.fallbackQueueMinutes <= 5 &&
      ['prefer-local', 'local-only', 'cloud-only'].includes(p.placement),
    'Invalid priority policy',
  )
  const valid = (t) =>
    t &&
    ['linux-x64', 'linux-arm64', 'macos-arm64', 'macos-x64'].includes(t.platform) &&
    /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$/.test(t.machineLabel || '') &&
    !['self-hosted', 'linux', 'macos', 'windows', 'x64', 'arm64', 'arm'].includes(t.machineLabel.toLowerCase())
  requireThat(
    (valid(p) || (p.platform === 'linux' && p.machineLabel === 'self-hosted')) &&
      valid(p.fallbackRunner) &&
      Object.keys(p.fallbackRunner).sort().join(',') === 'machineLabel,platform' &&
      p.machineLabel.toLowerCase() !== p.fallbackRunner.machineLabel.toLowerCase(),
    'Invalid queue targets',
  )
  requireThat(
    !env.LOCAL_PLATFORM && !env.MACHINE_LABEL && !env.LOCAL_QUEUE_MINUTES,
    'Manage priority queue targets and deadlines in Sluicework admin; clear manual runner overrides',
  )
  const placement = !env.PLACEMENT || env.PLACEMENT === 'configured' ? p.placement : env.PLACEMENT
  requireThat(
    ['prefer-local', 'local-only', 'cloud-only'].includes(placement) && sha(env.SOURCE_SHA || env.GITHUB_SHA),
    'Invalid queued build source or placement',
  )
  return {
    queueVersion: 3,
    policy: placement,
    sha: env.SOURCE_SHA || env.GITHUB_SHA,
    kind: env.BUILD_KIND || 'site',
    priority: p.priority,
  }
}
export const dispatcherHeartbeatMaxAgeMs = 6 * 60_000
export const dispatcherHeartbeatFutureToleranceMs = 30_000
function heartbeatError(kind, age, reason = '') {
  const observed = Number.isFinite(age) ? `observed age=${Math.trunc(age)}ms; ` : ''
  const error = new Error(`Dispatcher heartbeat is ${kind}${reason ? `: ${reason}` : ''} (${observed}expiry=${dispatcherHeartbeatMaxAgeMs}ms; future tolerance=${dispatcherHeartbeatFutureToleranceMs}ms)`)
  error.code = `DISPATCHER_HEARTBEAT_${kind.toUpperCase().replaceAll('-', '_')}`
  if (Number.isFinite(age)) error.ageMs = Math.trunc(age)
  error.maxAgeMs = dispatcherHeartbeatMaxAgeMs
  throw error
}
export async function queueReady(api, manifest, now = Date.now()) {
  const b = manifest.dispatcher
  requireThat(
    manifest.version === 3 && positive(b?.appId) && /^[\w.-]{1,100}$/.test(b.backendId || '') && sha(b.heartbeatSha),
    'Missing trusted dispatcher binding',
  )
  const deployedFile = await api(
    'GET',
    `/contents/.github/sluicework.json?ref=${encodeURIComponent(manifest.defaultBranch || 'main')}`,
  )
  const deployed = JSON.parse(Buffer.from(deployedFile.content, 'base64').toString('utf8'))
  requireThat(
    deployed.version === 3 && isDeepStrictEqual(deployed.dispatcher, b),
    'Priority integration is not installed on the default branch yet',
  )
  const checks = await allChecks(api, b.heartbeatSha, 'Sluicework dispatcher')
  const matches = checks.filter(
    (c) =>
      c.app?.id === b.appId &&
      c.external_id === `sluicework-dispatcher:${b.backendId}` &&
      c.head_sha === b.heartbeatSha,
  )
  if (matches.length === 0) heartbeatError('missing', undefined, 'no check matches the trusted App, backend and revision')
  if (matches.length !== 1) heartbeatError('ambiguous', undefined, `${matches.length} matching checks`)
  let health
  try { health = JSON.parse(matches[0].output?.text) } catch { heartbeatError('malformed', undefined, 'invalid JSON') }
  const at = typeof health?.at === 'string' ? Date.parse(health.at) : NaN
  const age = now - at
  if (!health || typeof health !== 'object' || Array.isArray(health) ||
      !Number.isFinite(now) || !Number.isFinite(at) ||
      !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(health.at) ||
      health.version !== 3 || health.backendId !== b.backendId || typeof health.ready !== 'boolean') {
    heartbeatError('malformed', age, 'invalid version, backend identity, readiness flag or timestamp')
  }
  if (age < -dispatcherHeartbeatFutureToleranceMs) heartbeatError('future-dated', age)
  if (age > dispatcherHeartbeatMaxAgeMs) heartbeatError('stale', age)
  if (!health.ready || matches[0].status !== 'completed' || matches[0].conclusion !== 'neutral') heartbeatError('unready', age)
}
export async function enqueue({ api, manifest, policy, env, event, config, ref, conditional, id = randomUUID() }) {
  await queueReady(api, { ...manifest, defaultBranch: policy.defaultBranch })
  const fileName = (env.GITHUB_WORKFLOW_REF || '').split('@')[0].split('/').at(-1)
  const rule = policy.coordinators[fileName]
  requireThat(
    rule && rule.kind === config.kind && uuid(id) && branch(ref) && sha(config.workflowSha || config.sha),
    'Unknown queued coordinator',
  )
  const request = {
    version: conditional ? 5 : 3,
    ...(conditional ? {conditional} : {}),
    backendId: manifest.dispatcher.backendId,
    id,
    parentId: Number(env.GITHUB_RUN_ID),
    parentAttempt: Number(env.GITHUB_RUN_ATTEMPT),
    checkId: 0,
    checkSha: event.pull_request?.head?.sha || env.GITHUB_SHA,
    sourceSha: config.sha,
    workflowSha: config.workflowSha || config.sha,
    ref,
    kind: rule.kind,
    placement: config.policy,
    prNumber: event.pull_request?.number || 0,
    baseSha: event.pull_request?.base?.sha || '',
  }
  requireThat(
    positive(request.parentId) && positive(request.parentAttempt) && sha(request.checkSha),
    'Invalid queue parent identity',
  )
  if (event.pull_request) {
    requireThat(
      positive(request.prNumber) && request.sourceSha === env.GITHUB_SHA &&
        request.workflowSha === request.checkSha,
      'Invalid queued PR source',
    )
    // The event's base SHA can lag the base used for GitHub's test merge.
    // Bind the request to that immutable merge before creating a pending check.
    const commit = await api('GET', `/git/commits/${request.sourceSha}`)
    requireThat(
      commit.parents?.length === 2 && commit.parents.every((p) => sha(p.sha)) &&
        commit.parents.filter((p) => p.sha === request.checkSha).length === 1,
      'Queued source is not the requested PR merge',
    )
    request.baseSha = commit.parents.find((p) => p.sha !== request.checkSha).sha
  }
  const check = await api('POST', '/check-runs', {
    name: rule.check,
    head_sha: request.checkSha,
    status: 'in_progress',
    external_id: `sluicework-v3:${request.parentId}:${request.parentAttempt}:${id}`,
    output: {
      title: 'Awaiting dispatcher admission',
      summary: `Run ${request.parentId} attempt ${request.parentAttempt} · ${config.priority} priority. The matching Sluicework queue receipt confirms admission and reports worker status.`,
    },
  })
  requireThat(positive(check.id), 'Missing queued build check')
  request.checkId = check.id
  const path = `${env.RUNNER_TEMP}/sluicework-request.json`
  writeFileSync(path, JSON.stringify(request), { mode: 0o600 })
  if (env.GITHUB_OUTPUT) appendFileSync(env.GITHUB_OUTPUT, `detached=true\nqueued=true\nhandoff_path=${path}\n`)
  if (env.GITHUB_STEP_SUMMARY)
    appendFileSync(
      env.GITHUB_STEP_SUMMARY,
      `Awaiting dispatcher admission for run ${request.parentId} attempt ${request.parentAttempt} (${config.priority} priority). Check the matching **Sluicework queue** receipt for admission and worker status. The **${rule.check}** check remains pending through worker completion and verification.\n`,
    )
  return request
}
async function allChecks(api, commit, name) {
  const checks = []
  const malformed = reason => {
    if (name === 'Sluicework dispatcher') heartbeatError('malformed', undefined, reason)
    throw new Error('Malformed authenticated check listing')
  }
  for (let page = 1; page <= 10; page++) {
    const list = await api(
      'GET',
      `/commits/${commit}/check-runs?check_name=${encodeURIComponent(name)}&filter=all&per_page=100&page=${page}`,
    )
    if (!list || !Array.isArray(list.check_runs) || list.check_runs.some(c => !c || typeof c !== 'object' || Array.isArray(c)) || !Number.isSafeInteger(list.total_count) || list.total_count < 0) malformed('invalid check listing')
    checks.push(...list.check_runs)
    if (checks.length >= list.total_count) return checks
    if (list.check_runs.length === 0) malformed('incomplete check listing')
  }
  throw new Error('Too many checks to authenticate')
}
export async function resolveQueuedCompletion(
  api,
  policy,
  repository,
  trigger,
  { parent, rule, file, worker, fromChild, retry, checks },
) {
  const binding = policy.dispatcher
  if (!binding) return null
  const prefix = `sluicework-v3:${parent.id}:${parent.run_attempt}:`
  const candidates = checks.filter(
    (c) =>
      c.app?.slug === 'github-actions' &&
      c.name === rule.check &&
      c.head_sha === parent.head_sha &&
      c.external_id?.startsWith(prefix),
  )
  if (!candidates.length) return null
  requireThat(candidates.length === 1, 'Ambiguous queued required check')
  const check = candidates[0],
    id = check.external_id.slice(prefix.length)
  requireThat(uuid(id), 'Invalid queued correlation')
  if (
    (check.status === 'completed' && !retry) ||
    checks.some(
      (c) =>
        c.app?.slug === 'github-actions' &&
        c.name === rule.check &&
        // Independent coordinators can share a check name on the same commit.
        // Only a check belonging to this parent can supersede its result.
        new RegExp(`^sluicework-v[13]:${parent.id}:`).test(c.external_id || '') &&
        c.id > check.id,
    )
  )
    return null
  if (trigger.queueRequestId && trigger.queueRequestId !== id) return null
  if (parent.status === 'completed' && parent.conclusion !== 'success') {
    // A failed upload cannot be accepted by the dispatcher. Failing its own
    // required check needs no worker authorization and can never deploy.
    return {
      check,
      parent,
      rule,
      workerSuccess: false,
      cancelled: parent.conclusion === 'cancelled',
      shouldDeploy: false,
      receipt: {
        version: 1,
        repository,
        parentId: parent.id,
        parentAttempt: parent.run_attempt,
        parentWorkflow: file,
        kind: rule.kind,
        checkSha: parent.head_sha,
        sourceSha: parent.head_sha,
        workflowSha: parent.head_sha,
        ref: parent.head_branch,
        prNumber: 0,
        baseSha: '',
        child: null,
      },
    }
  }
  const receipts = await allChecks(api, parent.head_sha, 'Sluicework queue')
  const selected = receipts.filter(
    (c) =>
      c.app?.id === binding.appId &&
      c.head_sha === parent.head_sha &&
      c.external_id === `sluicework-queue-v3:${parent.id}:${parent.run_attempt}:${id}`,
  )
  if (!selected.length) return null // dispatcher has not published this transition yet
  requireThat(selected.length === 1 && (selected[0].output?.text || '').length < 60000, 'Invalid dispatcher receipt')
  const published = JSON.parse(selected[0].output.text),
    r = published.request
  requireThat(
    published.version === 3 &&
      published.backendId === binding.backendId &&
      r?.id === id &&
      r.repository === repository &&
      r.parentId === parent.id &&
      r.parentAttempt === parent.run_attempt &&
      r.parentWorkflow === file &&
      r.kind === rule.kind &&
      r.checkId === check.id &&
      r.checkSha === parent.head_sha &&
      positive(r.artifactId) &&
      sha(r.sourceSha) &&
      sha(r.workflowSha) &&
      branch(r.ref),
    'Dispatcher receipt differs from parent',
  )
  const execution = r.policy?.execution
  if (r.publication) {
    requireThat(rule.publication && rule.workerWorkflow === r.workerWorkflow && parent.event !== 'pull_request' &&
      (rule.publication.branches || [policy.defaultBranch]).includes(r.ref) &&
      rule.publication.targets?.[r.publication.upstream?.kind || 'direct'] === r.publication.target,
      'Publication receipt differs from approved target')
  } else requireThat(!rule.publication, 'Publication coordinator returned an ordinary build')
  if (execution) {
    requireThat(policy.executionContract === 1 && ['linux-x64', 'linux-arm64'].includes(execution.platform), 'Unsupported execution contract')
    if (execution.capability || ['x64-docker', 'x64-actions-containers'].includes(execution.spotProfile)) requireThat(execution.capability === 'docker-shell-v1' && execution.platform === 'linux-x64' && ['x64-docker', 'x64-actions-containers'].includes(execution.spotProfile) && policy.capabilities?.includes(execution.capability), 'Unsupported or unapproved runner capability')
    const modes = execution.containerCapabilities || []
    const allowedModes = ['docker-job-v1', 'docker-service-v1', 'docker-action-v1']
    requireThat(Array.isArray(modes) && new Set(modes).size === modes.length && modes.every(mode => allowedModes.includes(mode) && policy.capabilities?.includes(mode)), 'Unapproved container capability')
    requireThat(execution.spotProfile === 'x64-actions-containers' ? modes.length > 0 && execution.capability === 'docker-shell-v1' : modes.length === 0, 'Container profile differs from accepted capabilities')
    requireThat(!execution.artifactTarget || /^[\w.-]{1,100}$/.test(execution.artifactTarget), 'Invalid artifact target')
    if (r.attempt) requireThat(r.attempt.target.platform === execution.platform, 'Selected runner differs from accepted platform')
    if (r.policy.spot) requireThat(r.policy.spot.platform === execution.platform && r.policy.spot.profile === execution.spotProfile, 'Spot policy differs from accepted platform/profile')
  }
  const cancelled = r.superseded === true
  if (cancelled) requireThat(parent.event === 'pull_request' && !r.publication && r.state === 'completed' &&
    r.conclusion === 'cancelled' && ['pr-head-changed', 'pr-base-changed', 'pr-closed', 'coordinator-rerun', 'coordinator-cancelled'].includes(r.supersededReason),
    'Invalid superseded PR receipt')
  if (!['completed', 'failed'].includes(r.state)) return null
  const list = await api('GET', `/actions/runs/${parent.id}/artifacts?per_page=100`)
  const matches = list.artifacts.filter((a) => a.name === `sluicework-request-${parent.run_attempt}`)
  requireThat(list.total_count <= 100 && matches.length === 1, 'Missing authenticated queue request')
  const parentArtifact = matches[0]
  requireThat(
    parentArtifact.id === r.artifactId &&
      parentArtifact.expired === false &&
      parentArtifact.workflow_run?.id === parent.id &&
      parentArtifact.workflow_run?.head_sha === parent.head_sha &&
      /^sha256:[a-f0-9]{64}$/.test(parentArtifact.digest || '') &&
      parentArtifact.size_in_bytes > 0 &&
      parentArtifact.size_in_bytes <= 32768,
    'Invalid immutable queue request',
  )
  // The original upload is downloaded and compared again by claim/deploy jobs.
  const receipt = {
    ...(r.conditional ? {conditional:r.conditional} : {}),
    version: 1,
    repository,
    parentId: parent.id,
    parentAttempt: parent.run_attempt,
    parentWorkflow: file,
    kind: r.kind,
    checkSha: r.checkSha,
    sourceSha: r.sourceSha,
    workflowSha: r.workflowSha,
    ref: r.ref,
    prNumber: 0,
    baseSha: '',
    child: null,
  }
  if (execution) receipt.execution = { platform: execution.platform, artifactTarget: execution.artifactTarget || '', ...(execution.capability ? { capability: execution.capability, runnerProfile: execution.spotProfile, ...(execution.containerCapabilities?.length ? { containerCapabilities: execution.containerCapabilities } : {}) } : {}) }
  // Request PR metadata is proven by the App, then rechecked against the API.
  let prNumber = 0,
    baseSha = ''
  if (parent.event === 'pull_request') {
    const bound = parent.pull_requests || []
    prNumber = r.prNumber || 0
    requireThat(!r.event || r.event === parent.event, 'Queued PR event differs')
    requireThat(Number.isSafeInteger(prNumber) && prNumber >= 0 && bound.length <= 1, 'Invalid queued PR binding')
    if (bound.length === 1) {
      requireThat(positive(bound[0].number) && (!prNumber || prNumber === bound[0].number), 'Queued PR binding differs')
      prNumber = bound[0].number
    } else requireThat(positive(prNumber) && r.event === 'pull_request', 'Missing queued PR binding')
    const pr = await api('GET', `/pulls/${prNumber}`)
    requireThat(
      pr.head?.repo?.full_name === repository &&
        pr.base?.repo?.full_name === repository &&
        allowedBuildBranch(policy, cancelled && r.prBaseRef ? r.prBaseRef : pr.base.ref) &&
        pr.user?.type === 'User' &&
        parent.actor?.type === 'User' &&
        ['OWNER', 'MEMBER', 'COLLABORATOR'].includes(pr.author_association),
      'Untrusted queued PR',
    )
    if (!cancelled && pr.head.sha !== r.checkSha) return null
    requireThat(cancelled ? r.workflowSha === r.checkSha && r.ref === parent.head_branch
      : r.workflowSha === pr.head.sha && r.ref === pr.head.ref, 'Queued PR workflow differs')
    const commit = await api('GET', `/git/commits/${r.sourceSha}`)
    requireThat(
      commit.parents?.some((p) => p.sha === r.checkSha) && commit.parents.length === 2,
      'Queued source is not a PR merge',
    )
    baseSha = commit.parents.find((p) => p.sha !== r.checkSha)?.sha || ''
    requireThat(sha(baseSha), 'Missing queued PR base')
  } else
    requireThat(
      ['push', 'workflow_dispatch'].includes(parent.event) &&
        r.sourceSha === parent.head_sha &&
        r.workflowSha === r.sourceSha &&
        r.ref === parent.head_branch &&
        (parent.event !== 'push' || allowedBuildBranch(policy, r.ref)),
      'Invalid queued source',
    )
  Object.assign(receipt, { prNumber, baseSha })
  if (r.publication) receipt.publication = r.publication
  const queueRequest = {
    version: r.conditional ? 5 : r.publication ? 4 : 3,
    ...(r.conditional ? {conditional:r.conditional} : {}),
    backendId: binding.backendId,
    id,
    parentId: r.parentId,
    parentAttempt: r.parentAttempt,
    checkId: r.checkId,
    checkSha: r.checkSha,
    sourceSha: r.sourceSha,
    workflowSha: r.workflowSha,
    ref: r.ref,
    kind: r.kind,
    placement: r.placement,
    prNumber,
    baseSha,
  }
  if (r.publication?.upstream) {
    const up = r.publication.upstream
    queueRequest.upstream = {parentId:up.parentId,parentAttempt:up.parentAttempt,kind:up.kind}
    if(r.conditional)queueRequest.operationKey=r.publication.operationKey
  } else if (r.publication) queueRequest.operationKey = r.publication.operationKey
  if (parent.status !== 'completed') return null
  const cancellation = () => ({ check, receipt, parent, parentArtifact, queueRequest, rule,
    cancelled: true, workerSuccess: false, shouldDeploy: false })
  if (cancelled && !r.attempt?.runId) return cancellation()
  if (r.state === 'failed' || !r.attempt?.runId)
    return { check, receipt, parent, parentArtifact, queueRequest, rule, workerSuccess: false, shouldDeploy: false }
  const a = r.attempt
  requireThat(
    positive(a.runId) &&
      new RegExp(`^${parent.id}-${parent.run_attempt}-${id}-(?:fallback[1-9][0-9]*-)?(?:local|cloud)$`).test(
        a.requestId,
      ),
    'Invalid selected queue attempt',
  )
  const child = await api('GET', `/actions/runs/${a.runId}`)
  const title = `Sluicework build ${a.requestId} @ ${r.sourceSha}`
  requireThat(
    child.id === a.runId &&
      child.workflow_id === worker.id &&
      child.event === 'workflow_dispatch' &&
      child.run_attempt === 1 &&
      child.repository?.full_name === repository &&
      child.head_repository?.full_name === repository &&
      child.head_sha === r.workflowSha &&
      child.head_branch === r.ref &&
      child.display_title === title,
    'Worker differs from App-selected attempt',
  )
  if (fromChild && trigger.id !== child.id) return null
  if (child.status !== 'completed') return null
  if (cancelled) {
    receipt.child = { id: child.id, attempt: 1, title, artifactName: '' }
    return { ...cancellation(), child }
  }
  const pool = a.target.platform === 'linux' && a.target.label === 'self-hosted'
  const os = pool || a.target.platform.startsWith('linux-') ? 'Linux' : 'macOS',
    arch = a.target.platform.endsWith('-arm64') ? 'ARM64' : 'X64'
  const pattern = r.publication ? 'sluicework-publication-{os}-{arch}' : policy.artifactPattern || (execution ? 'sluicework-{kind}-{os}-{arch}' : 'sluicework-arm64-{os}-{arch}')
  let artifactName = pattern.replace('{kind}', r.kind).replace('{os}', os).replace('{arch}', arch)
  if (pool && child.conclusion === 'success') {
    const uploaded = await api('GET', `/actions/runs/${child.id}/artifacts?per_page=100`)
    const names = ['X64', 'ARM64'].map((value) => pattern.replace('{kind}', r.kind).replace('{os}', 'Linux').replace('{arch}', value))
    const artifacts = uploaded.artifacts?.filter((value) => names.includes(value.name)) || []
    requireThat(Number.isSafeInteger(uploaded.total_count) && uploaded.total_count <= 100 && artifacts.length === 1, 'Missing or ambiguous Linux pool artifact')
    const artifact = artifacts[0]
    requireThat(positive(artifact.id) && artifact.expired === false && artifact.workflow_run?.id === child.id && artifact.workflow_run?.head_sha === child.head_sha, 'Linux pool artifact differs from the selected worker')
    artifactName = artifact.name
  }
  receipt.child = {
    id: child.id,
    attempt: 1,
    title,
    artifactName,
  }
  if (execution && child.conclusion === 'success') {
    const uploaded = await api('GET', `/actions/runs/${child.id}/artifacts?per_page=100`)
    const matches = uploaded.artifacts?.filter((artifact) => artifact.name === artifactName) || []
    requireThat(uploaded.total_count <= 100 && matches.length === 1, 'Missing or ambiguous native worker artifact')
    const artifact = matches[0]
    requireThat(positive(artifact.id) && artifact.expired === false && artifact.workflow_run?.id === child.id && artifact.workflow_run?.head_sha === child.head_sha && /^sha256:[a-f0-9]{64}$/.test(artifact.digest || '') && artifact.size_in_bytes > 0, 'Native artifact differs from the selected worker')
    Object.assign(receipt.child, { artifactId: artifact.id, artifactDigest: artifact.digest, executionPlatform: execution.platform, artifactTarget: execution.artifactTarget || '' })
  }
  if (execution) {
    const jobs = await api('GET', `/actions/runs/${child.id}/jobs?filter=latest&per_page=100`)
    const archLabel = execution.platform === 'linux-x64' ? 'x64' : 'arm64'
    const opposite = archLabel === 'x64' ? 'arm64' : 'x64'
    const executed = (jobs.jobs || []).filter((job) => job.runner_id > 0 && job.status === 'completed')
    requireThat(jobs.total_count <= 100 && executed.some((job) => {
      const labels = (job.labels || []).map((label) => label.toLowerCase())
      if (a.target.host === 'cloud') {
        const approved = archLabel === 'x64' ? ['ubuntu-24.04', 'ubuntu-22.04', 'ubuntu-latest'] : ['ubuntu-24.04-arm', 'ubuntu-22.04-arm']
        return approved.some((image) => labels.includes(image)) && !labels.includes('self-hosted')
      }
      return labels.includes('linux') && labels.includes(archLabel) && !labels.includes(opposite) && labels.includes(a.target.label.toLowerCase())
    }), 'No verified job on the selected runner architecture')
  }
  const workerSuccess = parent.conclusion === 'success' && child.conclusion === 'success'
  let currentDefaultSource = true
  if (execution && rule.deploy === true && parent.event !== 'pull_request') {
    const current = await api('GET', `/git/ref/heads/${encodeURIComponent(policy.defaultBranch)}`)
    currentDefaultSource = r.ref === policy.defaultBranch && current.object?.sha === r.sourceSha
  }

  return {
    check,
    receipt,
    parent,
    child,
    parentArtifact,
    queueRequest,
    rule,
    workerSuccess,
    shouldDeploy:
      workerSuccess && currentDefaultSource && rule.deploy === true && parent.event !== 'pull_request' && r.ref === policy.defaultBranch,
  }
}
export function authenticateQueuedRequest(result, text) {
  requireThat(
    typeof text === 'string' && text.length < 16384 && isDeepStrictEqual(JSON.parse(text), result.queueRequest),
    'Queue request differs from the authenticated parent upload',
  )
}
export function authenticateWorkerArtifact(receipt, bytes) {
  requireThat(receipt.execution && receipt.child && receipt.child.executionPlatform === receipt.execution.platform && receipt.child.artifactTarget === receipt.execution.artifactTarget && positive(receipt.child.artifactId), 'Missing verified native artifact handoff')
  const digest = 'sha256:' + createHash('sha256').update(bytes).digest('hex')
  requireThat(digest === receipt.child.artifactDigest, 'Downloaded artifact digest differs from the selected worker')
}
