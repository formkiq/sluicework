import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { queueOptions, queueReady, enqueue, resolveQueuedCompletion, authenticateQueuedRequest, allowedBuildBranch } from './queue.mjs'
const S = 'a'.repeat(40),
  BASE = 'b'.repeat(40),
  ID = '00000000-0000-4000-8000-000000000001'
const binding = { appId: 55, backendId: 'test', heartbeatSha: BASE }
const manifest = { version: 3, dispatcher: binding, defaultBranch: 'main' }
const policy = {
  defaultBranch: 'main',
  dispatcher: binding,
  coordinators: { 'ci.yml': { kind: 'site', check: 'build', deploy: true } },
  artifactPattern: 'sluicework-site-{os}-{arch}',
}
const routing = {
  version: 3,
  placement: 'prefer-local',
  platform: 'linux-x64',
  machineLabel: 'linux-runner-01',
  queueMinutes: 60,
  priority: 'low',
  fallbackQueueMinutes: 2,
  fallbackRunner: { platform: 'macos-arm64', machineLabel: 'mac-1' },
}
const health = {
  id: 9, name: 'Sluicework dispatcher', status: 'completed', conclusion: 'neutral',
  app: { id: 55 },
  head_sha: BASE,
  external_id: 'sluicework-dispatcher:test',
  output: { text: JSON.stringify({ version: 3, backendId: 'test', ready: true, at: new Date().toISOString() }) },
}
function readyAPI(method, path, body) {
  if (path.startsWith('/contents/')) return { content: Buffer.from(JSON.stringify(manifest)).toString('base64') }
  if (path.includes('/check-runs?')) return { total_count: 1, check_runs: [health] }
  if (method === 'POST' && path === '/check-runs') return { id: 8, ...body }
  throw new Error(`Unexpected API: ${method} ${path}`)
}
test('high and low profiles have fixed deadlines and never enter a hosted wait loop', () => {
  assert.equal(queueOptions({ GITHUB_SHA: S }, routing).priority, 'low')
  assert.equal(queueOptions({ GITHUB_SHA: S }, { ...routing, priority: 'high', queueMinutes: 15 }).priority, 'high')
  // Keep old policies readable while the application and workflows are upgraded.
  assert.equal(queueOptions({ GITHUB_SHA: S }, { ...routing, priority: 'high', queueMinutes: 5 }).priority, 'high')
  for (const bad of [
    { queueMinutes: 5 },
    { priority: 'high', queueMinutes: 10 },
    { priority: 'urgent' },
    { fallbackQueueMinutes: 60 },
    { unexpected: true },
    { fallbackRunner: { platform: 'macos-arm64', machineLabel: 'self-hosted' } },
  ])
    assert.throws(() => queueOptions({ GITHUB_SHA: S }, { ...routing, ...bad }))
  assert.throws(() => queueOptions({ GITHUB_SHA: S, LOCAL_QUEUE_MINUTES: '60' }, routing))
  assert.equal(queueOptions({}, { version: 2 }), null)
})
test('readiness requires the configured App-owned, fresh heartbeat and installed binding', async () => {
  await queueReady(readyAPI, manifest)
  for (const altered of [
    { app: { id: 99 } },
    { head_sha: S },
    { output: { text: JSON.stringify({ version: 3, backendId: 'test', ready: true, at: '2000-01-01' }) } },
  ]) {
    await assert.rejects(
      queueReady(
        (m, p, b) =>
          p.includes('/check-runs?') ? { total_count: 1, check_runs: [{ ...health, ...altered }] } : readyAPI(m, p, b),
        manifest,
      ),
    )
  }
  await assert.rejects(
    queueReady(
      (m, p, b) =>
        p.startsWith('/contents/')
          ? {
              content: Buffer.from(
                JSON.stringify({ ...manifest, dispatcher: { ...binding, backendId: 'other' } }),
              ).toString('base64'),
            }
          : readyAPI(m, p, b),
      manifest,
    ),
  )
})
test('enqueue uploads only identity and exits with a pending required check; no dispatch or polling', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'sw-queue-')),
    calls = []
  try {
    const env = {
      GITHUB_RUN_ID: '1',
      GITHUB_RUN_ATTEMPT: '1',
      GITHUB_REPOSITORY: 'o/r',
      GITHUB_WORKFLOW_REF: 'o/r/.github/workflows/ci.yml@refs/heads/main',
      GITHUB_SHA: S,
      RUNNER_TEMP: dir,
      GITHUB_OUTPUT: join(dir, 'outputs'),
      GITHUB_STEP_SUMMARY: join(dir, 'summary'),
    }
    const request = await enqueue({
      api: async (m, p, b) => {
        calls.push([m, p, b])
        return readyAPI(m, p, b)
      },
      manifest,
      policy,
      env,
      event: {},
      config: queueOptions(env, routing),
      ref: 'main',
      id: ID,
    })
    assert.equal(calls.find(([m,p]) => m === 'POST' && p === '/check-runs')[2].output.title, 'Awaiting dispatcher admission')
    assert.ok(readFileSync(env.GITHUB_STEP_SUMMARY,'utf8').includes(`run ${request.parentId} attempt ${request.parentAttempt}`))
    assert.equal(request.checkId, 8)
    assert.equal(request.id, ID)
    assert.deepEqual(JSON.parse(readFileSync(join(dir, 'sluicework-request.json'))), request)
    assert.match(readFileSync(env.GITHUB_OUTPUT, 'utf8'), /detached=true\nqueued=true/)
    assert.equal(calls.filter((c) => c[0] === 'POST').length, 1)
    assert.equal(calls.at(-1)[2].status, 'in_progress')
    assert.ok(!('priority' in request)) // class comes from protected server policy
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})
test('PR enqueue uses the actual merge base when the event base is stale', async () => {
  for (const eventBase of [BASE, 'c'.repeat(40)]) {
    const dir = mkdtempSync(join(tmpdir(), 'sw-queue-'))
    try {
      const env = { GITHUB_RUN_ID: '1', GITHUB_RUN_ATTEMPT: '1',
        GITHUB_WORKFLOW_REF: 'o/r/.github/workflows/ci.yml@refs/pull/7/merge',
        GITHUB_SHA: 'd'.repeat(40), RUNNER_TEMP: dir }
      const calls = []
      const request = await enqueue({
        api: async (m, p, b) => {
          calls.push([m, p, b])
          if (p === `/git/commits/${env.GITHUB_SHA}`) return { parents: [{ sha: BASE }, { sha: S }] }
          return readyAPI(m, p, b)
        }, manifest, policy, env,
        event: { pull_request: { number: 7, head: { sha: S }, base: { sha: eventBase } } },
        config: { ...queueOptions(env, routing), workflowSha: S }, ref: 'feature', id: ID,
      })
      assert.equal(request.baseSha, BASE)
      assert.equal(request.sourceSha, env.GITHUB_SHA)
      assert.equal(request.checkSha, S)
      assert.equal(request.workflowSha, S)
      assert.ok(calls.findIndex((c) => c[1].startsWith('/git/commits/')) <
        calls.findIndex((c) => c[0] === 'POST'))
      assert.deepEqual(JSON.parse(readFileSync(join(dir, 'sluicework-request.json'))), request)
    } finally { rmSync(dir, { recursive: true, force: true }) }
  }
})
test('PR enqueue rejects unbound sources before creating a pending check', async () => {
  const badParents = [undefined, [], [{ sha: S }], [{ sha: S }, { sha: S }],
    [{ sha: BASE }, { sha: BASE }], [{ sha: S }, { sha: 'invalid' }],
    [{ sha: BASE }, { sha: S }, { sha: 'c'.repeat(40) }]]
  for (const change of [
    ...badParents.map((parents) => ({ parents })),
    { parents: [{ sha: BASE }, { sha: S }], sourceSha: 'e'.repeat(40) },
    { parents: [{ sha: BASE }, { sha: S }], workflowSha: BASE },
  ]) {
    const dir = mkdtempSync(join(tmpdir(), 'sw-queue-'))
    try {
      const env = { GITHUB_RUN_ID: '1', GITHUB_RUN_ATTEMPT: '1',
        GITHUB_WORKFLOW_REF: 'o/r/.github/workflows/ci.yml@refs/pull/7/merge',
        GITHUB_SHA: 'd'.repeat(40), RUNNER_TEMP: dir }
      const writes = []
      await assert.rejects(enqueue({
        api: async (m, p, b) => {
          if (m !== 'GET') writes.push([m, p, b])
          if (p.startsWith('/git/commits/')) return { parents: change.parents }
          return readyAPI(m, p, b)
        }, manifest, policy, env,
        event: { pull_request: { number: 7, head: { sha: S }, base: { sha: BASE } } },
        config: { ...queueOptions(env, routing), sha: change.sourceSha || env.GITHUB_SHA,
          workflowSha: change.workflowSha || S }, ref: 'feature', id: ID,
      }), /Invalid queued PR source|Queued source is not the requested PR merge/)
      assert.deepEqual(writes, [])
      assert.throws(() => readFileSync(join(dir, 'sluicework-request.json')), { code: 'ENOENT' })
    } finally { rmSync(dir, { recursive: true, force: true }) }
  }
})
function fixture(extra = {}) {
  const selectedPolicy = { ...policy, ...(extra.execution ? { executionContract: 1 } : {}) }
  const parent = {
    id: 1,
    run_attempt: 1,
    head_sha: S,
    head_branch: 'main',
    status: 'completed',
    conclusion: 'success',
    event: 'push',
    repository: { full_name: 'o/r' },
    head_repository: { full_name: 'o/r' },
  }
  const check = {
    id: 8,
    name: 'build',
    app: { slug: 'github-actions' },
    head_sha: S,
    external_id: `sluicework-v3:1:1:${ID}`,
    status: 'in_progress',
  }
  const request = {
    id: ID,
    repository: 'o/r',
    parentId: 1,
    parentAttempt: 1,
    parentWorkflow: 'ci.yml',
    kind: 'site',
    checkId: 8,
    checkSha: S,
    sourceSha: S,
    workflowSha: S,
    ref: 'main',
    artifactId: 44,
    placement: 'prefer-local',
    state: 'completed',
    attempt: { runId: 2, requestId: `1-1-${ID}-local`, target: { platform: 'linux-x64' } },
  }
  if (extra.execution) {
    request.policy = { execution: { platform: 'linux-x64', spotProfile: 'x64-standard', spotQueueMinutes: 5, artifactTarget: 'x86_64-unknown-linux-musl' }, spot: { platform: 'linux-x64', profile: 'x64-standard' } }
    request.attempt.target = { platform: 'linux-x64', host: extra.cloud ? 'cloud' : 'local', label: 'sluicework-spot-native' }
    if (extra.cloud) request.attempt.requestId = `1-1-${ID}-cloud`
  }
  if (extra.pr) {
    parent.event = 'pull_request'; parent.actor = { type: 'User' }; parent.pull_requests = [{ number: 3 }]
    request.sourceSha = 'c'.repeat(40); request.ref = 'feature'; parent.head_branch = 'feature'
  }
  if (extra.branch) parent.head_branch = request.ref = extra.branch
  if (extra.publication) {
    request.kind='publish'; request.workerWorkflow='publish.yml'
    request.publication={target:'site',upstream:{parentId:90,parentAttempt:1,kind:'site'}}
  }
  const selected = {
    app: { id: 55 },
    head_sha: S,
    external_id: `sluicework-queue-v3:1:1:${ID}`,
    output: { text: JSON.stringify({ version: 3, backendId: 'test', request }) },
  }
  const artifact = {
    id: 44,
    name: 'sluicework-request-1',
    expired: false,
    workflow_run: { id: 1, head_sha: S },
    digest: 'sha256:' + 'd'.repeat(64),
    size_in_bytes: 400,
  }
  const child = {
    id: 2,
    workflow_id: 9,
    event: 'workflow_dispatch',
    run_attempt: 1,
    repository: { full_name: 'o/r' },
    head_repository: { full_name: 'o/r' },
    head_sha: S,
    head_branch: request.ref,
    display_title: `Sluicework build ${request.attempt.requestId} @ ${request.sourceSha}`,
    status: 'completed',
    conclusion: 'success',
  }
  const childArtifacts = extra.execution ? [{ id: 77, name: 'sluicework-site-Linux-X64', expired: false, digest: 'sha256:' + 'f'.repeat(64), size_in_bytes: 2000, workflow_run: { id: 2, head_sha: S } }] : []
  const api = async (m, p) => {
    if (extra.execution && p === '/actions/runs/2/jobs?filter=latest&per_page=100') return { total_count: 1, jobs: [{ runner_id: 42, status: 'completed', labels: extra.labels || (extra.cloud ? ['ubuntu-24.04'] : ['self-hosted', 'Linux', 'X64', 'sluicework-spot-native']) }] }
    if (p === '/git/ref/heads/main') return { object: { sha: extra.currentDefaultSHA || S } }
    if (extra.pr && p === '/pulls/3') return { head: { sha: extra.currentPrSHA || S, ref: 'feature', repo: { full_name: 'o/r' } }, base: { ref: extra.baseBranch || 'main', repo: { full_name: 'o/r' } }, user: { type: 'User' }, author_association: 'MEMBER' }
    if (extra.pr && p.startsWith('/git/commits/')) return { parents: [{ sha: S }, { sha: BASE }] }
    if (p.includes('check_name=Sluicework%20queue')) return { total_count: 1, check_runs: [selected] }
    if (p === '/actions/runs/1/artifacts?per_page=100') return { total_count: 1, artifacts: [artifact] }
    if (p === '/actions/runs/2') return child
    if (p === '/actions/runs/2/artifacts?per_page=100') return { total_count: childArtifacts.length, artifacts: childArtifacts }
    throw new Error('Unexpected API ' + p)
  }
  const checks = [check]
  const resolve = () =>
    resolveQueuedCompletion(
      api,
      selectedPolicy,
      'o/r',
      { id: 2, run_attempt: 1 },
      {
        parent,
        rule: extra.publication ? {kind:'publish',check:'build',deploy:false,workerWorkflow:'publish.yml',publication:{targets:{site:'site'}}} : policy.coordinators['ci.yml'],
        file: 'ci.yml',
        worker: { id: 9 },
        fromChild: true,
        retry: false,
        checks,
      },
    )
  return { parent, check, checks, request, selected, artifact, child, childArtifacts, selectedPolicy, resolve }
}
test('additional literal build branches do not grant publication eligibility', async () => {
  for (const pr of [false, true]) {
    const f = fixture(pr ? { pr: true, baseBranch: 'release/1.0' } : { branch: 'release/1.0' })
    await assert.rejects(f.resolve(), /Untrusted queued PR|Invalid queued source/)
    f.selectedPolicy.additionalBranches = ['release/1.0']
    const result = await f.resolve()
    assert.equal(result.workerSuccess, true)
    assert.equal(result.shouldDeploy, false)
  }
})
test('build branch selection requires an explicit literal allowlist', () => {
  assert.equal(allowedBuildBranch(policy, 'release/1.0'), false)
  assert.equal(allowedBuildBranch({ ...policy, additionalBranches: ['release/1.0'] }, 'release/1.0'), true)
  for (const extra of [['main'], ['release/*'], ['release/1.0', 'release/1.0'], ['../main'], 'release/1.0'])
    assert.throws(() => allowedBuildBranch({ ...policy, additionalBranches: extra }, 'main'))
})
test('completion trusts the App-selected attempt plus the immutable parent request', async () => {
  const f = fixture(),
    r = await f.resolve()
  assert.equal(r.workerSuccess, true)
  assert.equal(r.shouldDeploy, true)
  assert.equal(r.receipt.child.artifactName, 'sluicework-site-Linux-X64')
  authenticateQueuedRequest(r, JSON.stringify(r.queueRequest))
  assert.throws(() => authenticateQueuedRequest(r, JSON.stringify({ ...r.queueRequest, sourceSha: BASE })))
})
test('an Actions-owned fake selection cannot authorize a result', async () => {
  const f = fixture()
  f.selected.app.id = 15368
  assert.equal(await f.resolve(), null)
})
test('wrong parent, source, workflow, artifact or worker attempt fail closed', async () => {
  for (const alter of [
    (f) => (f.artifact.workflow_run.head_sha = BASE),
    (f) => (f.artifact.id = 99),
    (f) => (f.child.head_sha = BASE),
    (f) => (f.child.run_attempt = 2),
    (f) => (f.child.display_title += ' forged'),
    (f) => (f.child.repository.full_name = 'evil/r'),
  ]) {
    const f = fixture()
    alter(f)
    await assert.rejects(f.resolve())
  }
})
test('unselected old attempts and duplicate completion do nothing', async () => {
  const f = fixture()
  f.child.id = 3
  await assert.rejects(f.resolve())
  const g = fixture()
  g.check.status = 'completed'
  assert.equal(await g.resolve(), null)
})
test('independent parents sharing a check name do not suppress authenticated completion', async () => {
  for (const version of [1, 3]) {
    const f = fixture()
    f.checks.push({ ...f.check, id: 9, external_id: `sluicework-v${version}:11:1:${ID}` })
    const result = await f.resolve()
    assert.equal(result.check.id, f.check.id)
    assert.equal(result.workerSuccess, true)
    authenticateQueuedRequest(result, JSON.stringify(result.queueRequest))
  }
})
test('a newer check for the same parent still supersedes its earlier attempt', async () => {
  for (const version of [1, 3]) {
    const f = fixture()
    f.checks.push({ ...f.check, id: 9, external_id: `sluicework-v${version}:1:2:${ID}` })
    assert.equal(await f.resolve(), null)
  }
})
test('duplicate correlation checks for one parent attempt remain ambiguous', async () => {
  const f = fixture()
  f.checks.push({ ...f.check, id: 9 })
  await assert.rejects(f.resolve(), /Ambiguous queued required check/)
})
test('a selected failed worker reports failure without deployment or a retry', async () => {
  const f = fixture()
  f.child.conclusion = 'failure'
  const r = await f.resolve()
  assert.equal(r.workerSuccess, false)
  assert.equal(r.shouldDeploy, false)
})

test('a failed parent upload fails its required check without waiting for a selection', async () => {
  const f = fixture()
  f.parent.conclusion = 'failure'
  const result = await f.resolve()
  assert.equal(result.workerSuccess, false)
  assert.equal(result.shouldDeploy, false)
  assert.equal(result.parentArtifact, undefined)
})

test('existing v3 completion accepts a source-bound Spot attempt without a consumer upgrade', async () => {
  const f = fixture()
  f.request.policy = { spot: { profile: 'standard', queueMinutes: 5, startupMinutes: 10, runtimeMinutes: 90 } }
  f.request.spot = { allocation: { id: ID, state: 'ready', label: 'sluicework-spot-test' } }
  f.request.attempt.tier = 2
  f.request.attempt.target = { host: 'local', platform: 'linux-arm64', label: 'sluicework-spot-test' }
  f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
  const r = await f.resolve()
  assert.equal(r.workerSuccess, true)
  assert.equal(r.receipt.child.artifactName, 'sluicework-site-Linux-ARM64')
})

test('generic primary Linux pool needs neither a custom label nor architecture but preserves explicit fallback', () => {
  const pool = { ...routing, platform: 'linux', machineLabel: 'self-hosted' }
  assert.equal(queueOptions({ GITHUB_SHA: S }, pool).priority, routing.priority)
  for (const changed of [{ machineLabel: 'linux-runner-01' }, { platform: 'macos-arm64' }, { fallbackRunner: { platform: 'linux', machineLabel: 'self-hosted' } }])
    assert.throws(() => queueOptions({ GITHUB_SHA: S }, { ...pool, ...changed }))
})

test('Linux pool completion derives the actual artifact architecture from its authenticated worker', async () => {
  for (const arch of ['ARM64', 'X64']) {
    const f = fixture()
    f.request.attempt.target = { host: 'local', platform: 'linux', label: 'self-hosted' }
    f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
    f.childArtifacts.push({ id: 88, name: `sluicework-site-Linux-${arch}`, expired: false, workflow_run: { id: f.child.id, head_sha: f.child.head_sha } })
    assert.equal((await f.resolve()).receipt.child.artifactName, `sluicework-site-Linux-${arch}`)
    f.childArtifacts.push({ ...f.childArtifacts[0], id: 89, name: `sluicework-site-Linux-${arch === 'ARM64' ? 'X64' : 'ARM64'}` })
    await assert.rejects(f.resolve(), /ambiguous/)
    f.childArtifacts.pop(); f.childArtifacts[0].workflow_run.id = 99
    await assert.rejects(f.resolve(), /differs/)
    f.childArtifacts.length = 0
    await assert.rejects(f.resolve(), /Missing/)
  }
})

test('native completion authenticates runner architecture, immutable worker artifact and current default source', async () => {
  for (const cloud of [false, true]) {
    const f = fixture({ execution: true, cloud }), result = await f.resolve()
    assert.equal(result.shouldDeploy, true)
    assert.equal(result.receipt.execution.platform, 'linux-x64')
    assert.equal(result.receipt.child.artifactTarget, 'x86_64-unknown-linux-musl')
    assert.equal(result.receipt.child.artifactId, 77)
    assert.match(result.receipt.child.artifactDigest, /^sha256:/)
  }
  await assert.rejects(fixture({ execution: true, labels: ['self-hosted', 'Linux', 'ARM64', 'sluicework-spot-native'] }).resolve())
  const expired = fixture({ execution: true }); expired.childArtifacts[0].expired = true
  await assert.rejects(expired.resolve())
  const digest = fixture({ execution: true }); digest.childArtifacts[0].digest = 'unverified'
  await assert.rejects(digest.resolve())
  assert.equal((await fixture({ execution: true, currentDefaultSHA: BASE }).resolve()).shouldDeploy, false)
  const pr = await fixture({ execution: true, pr: true }).resolve()
  assert.equal(pr.workerSuccess, true); assert.equal(pr.shouldDeploy, false)
})


test('Docker completion binds capability/profile on both Spot and hosted fallback', async () => {
  for (const cloud of [false, true]) {
    const f = fixture({ execution: true, cloud })
    f.request.policy.execution.spotProfile = 'x64-docker'
    f.request.policy.execution.capability = 'docker-shell-v1'
    f.request.policy.spot.profile = 'x64-docker'
    f.selectedPolicy.capabilities = ['docker-shell-v1']
    f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
    const result = await f.resolve()
    assert.equal(result.receipt.execution.capability, 'docker-shell-v1')
    assert.equal(result.receipt.execution.runnerProfile, 'x64-docker')
    assert.equal(result.receipt.child.artifactTarget, 'x86_64-unknown-linux-musl')
    delete f.request.policy.execution.capability
    f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
    await assert.rejects(f.resolve(), /capability/)
    f.request.policy.execution.capability = 'docker-shell-v1'
    f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
    f.selectedPolicy.capabilities = []
    await assert.rejects(f.resolve(), /capability/)
  }
})

test('container handoff requires each manifest capability on Spot and same-architecture hosted fallback', async () => {
  for (const cloud of [false, true]) {
    const f = fixture({ execution: true, cloud })
    Object.assign(f.request.policy.execution, { spotProfile: 'x64-actions-containers', capability: 'docker-shell-v1', containerCapabilities: ['docker-job-v1', 'docker-action-v1'] })
    f.request.policy.spot.profile = 'x64-actions-containers'
    f.selectedPolicy.capabilities = ['docker-shell-v1', 'docker-job-v1', 'docker-action-v1']
    f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
    const result = await f.resolve()
    assert.deepEqual(result.receipt.execution.containerCapabilities, ['docker-job-v1', 'docker-action-v1'])
    assert.equal(result.receipt.child.artifactTarget, 'x86_64-unknown-linux-musl')
    f.selectedPolicy.capabilities = ['docker-shell-v1', 'docker-job-v1']
    await assert.rejects(f.resolve(), /container capability/)
  }
})

test('publication completion reconstructs version 4 without altering the build contract',async()=>{
 const f=fixture({publication:true}),result=await f.resolve()
 assert.equal(result.queueRequest.version,4)
 assert.deepEqual(result.queueRequest.upstream,{parentId:90,parentAttempt:1,kind:'site'})
 assert.equal(result.receipt.child.artifactName,'sluicework-publication-Linux-X64')
 assert.equal(result.shouldDeploy,false)
 authenticateQueuedRequest(result,JSON.stringify(result.queueRequest))
 assert.throws(()=>authenticateQueuedRequest(result,JSON.stringify({...result.queueRequest,version:3})))
})

for (const selected of [true, false]) test(`authenticated superseded PR reports cancellation without artifacts (worker=${selected})`, async () => {
 const f = fixture({pr:true,currentPrSHA:BASE});
 Object.assign(f.request,{superseded:true,supersededReason:'pr-head-changed',conclusion:'cancelled'});
 if (!selected) delete f.request.attempt;
 f.selected.output.text=JSON.stringify({version:3,backendId:'test',request:f.request});
 const result=await f.resolve();assert.equal(result.cancelled,true);assert.equal(result.workerSuccess,false);assert.equal(result.shouldDeploy,false);
 authenticateQueuedRequest(result,JSON.stringify(result.queueRequest));
 if(selected){f.child.status='in_progress';assert.equal(await f.resolve(),null);f.child.status='completed';f.child.head_sha=BASE;await assert.rejects(f.resolve(),/Worker differs/);}
 f.selected.app.id=99;assert.equal(await f.resolve(),null);
});
test('supersession cannot cancel a non-PR build or manufacture a publication result',async()=>{
 for(const pr of [false,true]){
  const f=fixture({pr});Object.assign(f.request,{superseded:true,supersededReason:'pr-head-changed',conclusion:pr?'success':'cancelled'});
  f.selected.output.text=JSON.stringify({version:3,backendId:'test',request:f.request});await assert.rejects(f.resolve(),/Invalid superseded PR/);
 }
});


test('closed PR cancellation keeps the admitted identity after GitHub removes run associations', async () => {
  const f = fixture({ pr: true })
  f.parent.pull_requests = []
  Object.assign(f.request, { event: 'pull_request', prNumber: 3, superseded: true, supersededReason: 'pr-closed', conclusion: 'cancelled' })
  f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
  const result = await f.resolve()
  assert.equal(result.cancelled, true)
  assert.equal(result.shouldDeploy, false)
  authenticateQueuedRequest(result, JSON.stringify(result.queueRequest))
  assert.throws(() => authenticateQueuedRequest(result, JSON.stringify({ ...result.queueRequest, prNumber: 4 })))
  f.parent.pull_requests = [{ number: 4 }]
  await assert.rejects(f.resolve(), /Queued PR binding differs/)
  f.parent.pull_requests = []
  delete f.request.prNumber
  f.selected.output.text = JSON.stringify({ version: 3, backendId: 'test', request: f.request })
  await assert.rejects(f.resolve(), /Missing queued PR binding/)
})

test('conditional build and publication completion retain version five and immutable attempt identity',async()=>{
 for(const publication of [false,true]){
  const f=fixture({publication})
  const conditional={version:1,target:'site',intentId:'00000000-0000-4000-8000-000000000002',releaseId:'00000000-0000-4000-8000-000000000003',generation:1,manifestDigest:'sha256:'+'d'.repeat(64),dueDigest:'sha256:'+'e'.repeat(64)}
  f.request.conditional=conditional
  if(publication)f.request.publication.operationKey=conditional.intentId
  f.selected.output.text=JSON.stringify({version:3,backendId:'test',request:f.request})
  const result=await f.resolve()
  assert.equal(result.queueRequest.version,5);assert.deepEqual(result.receipt.conditional,conditional);assert.deepEqual(result.queueRequest.conditional,conditional)
  if(publication)assert.equal(result.queueRequest.operationKey,conditional.intentId)
  authenticateQueuedRequest(result,JSON.stringify(result.queueRequest))
  assert.throws(()=>authenticateQueuedRequest(result,JSON.stringify({...result.queueRequest,conditional:{...conditional,intentId:conditional.releaseId}})))
 }
})
