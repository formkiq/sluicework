// Opt-in publication uses a separate reviewed workflow and an App-selected
// ephemeral worker. This module never reads or exports production credentials.
import { randomUUID } from 'node:crypto'
import { appendFileSync, writeFileSync, readFileSync, readdirSync, lstatSync, mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { isDeepStrictEqual } from 'node:util'
import { queueOptions, queueReady, allowedBuildBranch } from './queue.mjs'
import { resolveCompletion, authenticateHandoff } from './events.mjs'

const positive = n => Number.isSafeInteger(n) && n > 0
const sha = s => typeof s === 'string' && /^[a-f0-9]{40}$/.test(s)
const name = s => typeof s === 'string' && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/.test(s)
const uuid = s => typeof s === 'string' && /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(s)
function requireThat(v,m) { if (!v) throw new Error(m) }
function emit(env, values) {
  if (!env.GITHUB_OUTPUT) return
  for (const [key,value] of Object.entries(values)) {
    requireThat(!/[\r\n]/.test(String(value)), 'Unsafe publication output')
    appendFileSync(env.GITHUB_OUTPUT, `${key}=${value}\n`)
  }
}
export function publicationRule(policy, file, branch) {
  const rule = policy.coordinators?.[file]
  const p = rule?.publication
  const branches = p?.branches || [policy.defaultBranch]
  requireThat(p && p.targets && Object.keys(p.targets).length > 0 && Object.keys(p.targets).length <= 16 &&
    Object.entries(p.targets).every(([k,v]) => name(k) && name(v)) &&
    Array.isArray(branches) && branches.length > 0 && branches.length <= 32 &&
    new Set(branches).size === branches.length && branches.every(b => allowedBuildBranch(policy,b)) &&
    branches.includes(branch) && /^[A-Za-z0-9][A-Za-z0-9_.-]*\.yml$/.test(rule.workerWorkflow || '') &&
    rule.workerWorkflow !== 'sluicework-build.yml', 'Unapproved publication workflow or branch')
  return rule
}
async function checks(api, commit, checkName) {
  const found = []
  for (let page=1;page<=10;page++) {
    const r = await api('GET', `/commits/${commit}/check-runs?check_name=${encodeURIComponent(checkName)}&filter=all&per_page=100&page=${page}`)
    found.push(...r.check_runs)
    if (found.length >= r.total_count) return found
  }
  throw new Error('Publication check pagination limit exceeded')
}
function upstreamReference(value) {
  if (!value) return undefined
  requireThat(positive(value.parentId) && positive(value.parentAttempt) && name(value.kind) && value.kind !== 'direct', 'Invalid upstream build reference')
  return { parentId:value.parentId, parentAttempt:value.parentAttempt, kind:value.kind }
}
export async function enqueuePublication({ api, manifest, policy, env, upstream, operationKey, conditional, context = {}, id = randomUUID() }) {
  requireThat(['workflow_dispatch','push'].includes(env.GITHUB_EVENT_NAME), 'PRs cannot enqueue publication')
  const file = (env.GITHUB_WORKFLOW_REF || '').split('@')[0].split('/').at(-1)
  const rule = publicationRule(policy,file,env.GITHUB_REF_NAME)
  const ref = upstreamReference(upstream)
  const target = rule.publication.targets[ref?.kind || 'direct']
  if(conditional){requireThat(ref&&conditional.version===1&&conditional.target===target&&uuid(conditional.releaseId)&&uuid(conditional.intentId)&&positive(conditional.generation)&&/^sha256:[a-f0-9]{64}$/.test(conditional.manifestDigest)&&/^sha256:[a-f0-9]{64}$/.test(conditional.dueDigest),'Invalid conditional publication reference');operationKey=conditional.intentId}
  requireThat(name(target) && uuid(id) && (ref ? operationKey === undefined || operationKey === conditional?.intentId : name(operationKey)), 'Invalid publication target or operation identity')
  await queueReady(api,{ ...manifest, defaultBranch:policy.defaultBranch })
  const heartbeat = (await checks(api,manifest.dispatcher.heartbeatSha,'Sluicework dispatcher')).filter(c =>
    c.app?.id === manifest.dispatcher.appId && c.external_id === `sluicework-dispatcher:${manifest.dispatcher.backendId}`)
  requireThat(heartbeat.length === 1 && JSON.parse(heartbeat[0].output?.text || '{}').publicationContract === 1,
    'Install dispatcher publication contract 1 before enabling queued publication')
  const selected = queueOptions(env,manifest.defaults)
  requireThat(selected && sha(env.GITHUB_SHA) && selected.sha === env.GITHUB_SHA, 'Publication must use the immutable coordinator source')
  const current = await api('GET', `/git/ref/heads/${env.GITHUB_REF_NAME.split('/').map(encodeURIComponent).join('/')}`)
  if (current.object?.sha !== env.GITHUB_SHA) { emit(env,{queued:false,current:false}); return null }
  const request = { version:conditional?5:4,...(conditional?{conditional}:{}),backendId:manifest.dispatcher.backendId,id,parentId:Number(env.GITHUB_RUN_ID),
    parentAttempt:Number(env.GITHUB_RUN_ATTEMPT),checkId:0,checkSha:env.GITHUB_SHA,sourceSha:env.GITHUB_SHA,
    workflowSha:env.GITHUB_SHA,ref:env.GITHUB_REF_NAME,kind:rule.kind,placement:selected.policy,prNumber:0,baseSha:'',
    ...(ref ? {upstream:ref,...(conditional?{operationKey}:{})} : {operationKey}) }
  requireThat(positive(request.parentId) && positive(request.parentAttempt), 'Invalid publication coordinator identity')
  const payload = {version:1,requestId:id,sourceSha:request.sourceSha,target,...(ref ? {upstream:ref,...(conditional?{operationKey}:{})} : {operationKey}),values:context}
  requireThat(JSON.stringify(payload).length < 24000, 'Publication context is too large')
  const check = await api('POST','/check-runs',{name:rule.check,head_sha:request.checkSha,status:'in_progress',
    external_id:`sluicework-v3:${request.parentId}:${request.parentAttempt}:${id}`,
    output:{title:'Publication queued',summary:'The shared dispatcher selects an eligible isolated publisher.'}})
  requireThat(positive(check.id), 'Missing publication check')
  request.checkId = check.id
  const path = join(env.RUNNER_TEMP,'sluicework-request.json')
  const contextPath = join(env.RUNNER_TEMP,'sluicework-publication-context.json')
  writeFileSync(path,JSON.stringify(request),{mode:0o600})
  writeFileSync(contextPath,JSON.stringify(payload),{mode:0o600})
  emit(env,{detached:true,queued:true,current:true,handoff_path:path,context_path:contextPath})
  return request
}

export async function selectedPublication({api,manifest,policy,env,managementOnly=false}) {
  const match = /^([1-9][0-9]*)-([1-9][0-9]*)-([a-f0-9-]{36})-(?:fallback[1-9][0-9]*-)?(?:local|cloud)$/.exec(env.REQUEST_ID || '')
  requireThat(match && uuid(match[3]) && positive(Number(env.GITHUB_RUN_ID)) && sha(env.SOURCE_SHA) && env.SOURCE_SHA === env.GITHUB_SHA,
    'Invalid publication worker identity')
  const parentId=Number(match[1]), attempt=Number(match[2]), id=match[3]
  const receipts = (await checks(api,env.SOURCE_SHA,'Sluicework queue')).filter(c =>
    c.app?.id === manifest.dispatcher.appId && c.external_id === `sluicework-queue-v3:${parentId}:${attempt}:${id}` && c.head_sha === env.SOURCE_SHA)
  if (receipts.length === 0) return null
  requireThat(receipts.length === 1 && (receipts[0].output?.text || '').length < 60000, 'Ambiguous publication selection')
  const receipt=JSON.parse(receipts[0].output.text), r=receipt.request
  requireThat(receipt.version === 3 && receipt.backendId === manifest.dispatcher.backendId && r?.id === id &&
    r.repository === env.GITHUB_REPOSITORY && r.parentId === parentId && r.parentAttempt === attempt &&
    r.sourceSha === env.SOURCE_SHA && r.workflowSha === env.GITHUB_SHA && r.checkSha === r.sourceSha && r.publication,
    'Publication receipt differs from this worker')
  const rule=publicationRule(policy,r.parentWorkflow,r.ref)
  const target=rule.publication.targets[r.publication.upstream?.kind || 'direct']
  if (r.attempt?.requestId === env.REQUEST_ID && !positive(r.attempt.runId)) return null
  requireThat(r.kind === rule.kind && r.workerWorkflow === rule.workerWorkflow && r.publication.target === target &&
    ['dispatching','waiting','running'].includes(r.state) && !r.attempt?.cancelRequested &&
    (env.GITHUB_WORKFLOW_REF || '').split('@')[0] === `${r.repository}/.github/workflows/${rule.workerWorkflow}` &&
    r.attempt?.requestId === env.REQUEST_ID && r.attempt.runId === Number(env.GITHUB_RUN_ID), 'Worker was not selected for this publication')
  requireThat(managementOnly || (r.attempt.target.host === 'cloud' ? env.RUNNER_ENVIRONMENT === 'github-hosted' :
    r.spot?.allocation && !r.spot.released && r.attempt.target.label === r.spot.allocation.label
    ), 'Publication requires an isolated selected runner')
  const parent=await api('GET',`/actions/runs/${parentId}`)
  const coordinator=await api('GET',`/actions/workflows/${r.parentWorkflow}`)
  const worker=await api('GET',`/actions/runs/${env.GITHUB_RUN_ID}`)
  const workflow=await api('GET',`/actions/workflows/${rule.workerWorkflow}`)
  requireThat(parent.workflow_id === coordinator.id && parent.path === `.github/workflows/${r.parentWorkflow}` &&
    parent.run_attempt === attempt && parent.status === 'completed' && parent.conclusion === 'success' &&
    parent.head_sha === r.sourceSha && parent.head_branch === r.ref && parent.event !== 'pull_request' &&
    parent.repository?.full_name === r.repository && parent.head_repository?.full_name === r.repository &&
    worker.workflow_id === workflow.id && worker.head_sha === r.workflowSha && worker.head_branch === r.ref &&
    worker.event === 'workflow_dispatch' && worker.run_attempt === 1 && worker.repository?.full_name === r.repository &&
    worker.head_repository?.full_name === r.repository && worker.display_title === `Sluicework build ${env.REQUEST_ID} @ ${r.sourceSha}`,
    'Publication run provenance differs')
  const list=await api('GET',`/actions/runs/${parentId}/artifacts?per_page=100`)
  const contexts=list.artifacts.filter(a => a.name === `sluicework-publication-context-${attempt}`)
  requireThat(list.total_count <= 100 && contexts.length === 1 && validArtifact(contexts[0],parentId,r.sourceSha,32768), 'Invalid publication context artifact')
  return {request:r,rule,contextArtifact:contexts[0]}
}
function validArtifact(a, run, source, limit) {
  return positive(a.id) && a.expired === false && a.workflow_run?.id === run && a.workflow_run?.head_sha === source &&
    /^sha256:[a-f0-9]{64}$/.test(a.digest || '') && positive(a.size_in_bytes) && a.size_in_bytes <= limit
}
export function authenticatePublicationContext(selected,text) {
  requireThat(typeof text === 'string' && text.length <= 32768, 'Invalid publication context')
  const c=JSON.parse(text),r=selected.request,p=r.publication
  const ref=upstreamReference(p.upstream)
  requireThat(c.version === 1 && c.requestId === r.id && c.sourceSha === r.sourceSha && c.target === p.target &&
    isDeepStrictEqual(c.upstream,ref) && c.operationKey === p.operationKey &&
    c.values && typeof c.values === 'object' && !Array.isArray(c.values), 'Publication context belongs to another request')
  return c.values
}
export async function publicationCurrent(api,selected) {
  const r=selected.request
  const current=await api('GET',`/git/ref/heads/${r.ref.split('/').map(encodeURIComponent).join('/')}`)
  return current.object?.sha === r.sourceSha
}
export function writePublicationResult(root,selected,status,env,evidence) {
  requireThat(['published','superseded'].includes(status), 'Invalid publication outcome')
  const r=selected.request
  mkdirSync(root,{recursive:true})
  requireThat(readdirSync(root).length === 0, 'Publication result must start empty')
  requireThat(!r.conditional||status==='superseded'||evidence?.version===2,'Conditional publication requires verified render and inventory evidence')
  const value={version:evidence||r.conditional?2:1,repository:r.repository,sourceSha:r.sourceSha,runId:Number(env.GITHUB_RUN_ID),
    target:r.publication.target,operationKey:r.publication.operationKey || '',status,...(evidence?{evidence}:{})}
  requireThat(value.runId === r.attempt.runId, 'Publication result run differs')
  writeFileSync(join(root,'publication.json'),JSON.stringify(value)+'\n',{mode:0o600})
  return value
}
export function verifyPublicationResult(root,result) {
  requireThat(result.receipt.publication && result.child && result.workerSuccess, 'Missing successful publication selection')
  requireThat(JSON.stringify(readdirSync(root)) === '["publication.json"]', 'Unexpected publication output')
  const path=join(root,'publication.json'),stat=lstatSync(path)
  requireThat(stat.isFile() && !stat.isSymbolicLink() && stat.size < 16384, 'Invalid publication receipt file')
  const value=JSON.parse(readFileSync(path,'utf8')),r=result.receipt,p=r.publication
  requireThat((value.version === 1 || value.version === 2) && (!r.conditional || value.version===2) && value.repository === r.repository && value.sourceSha === r.sourceSha &&
    value.runId === result.child.id && value.target === p.target && value.operationKey === (p.operationKey || '') &&
    ['published','superseded'].includes(value.status), 'Publication result differs from the selected attempt')
  if(value.version===2&&value.status!=='superseded')requireThat(value.evidence?.version===2&&value.evidence.sourceSha===r.sourceSha&&value.evidence.workerRunId===result.child.id&&value.evidence.target===p.target,'Publication evidence differs from selected worker')
  return value
}

export function assertPublicationUpstream(selected,result) {
  const r=selected.request, up=r.publication.upstream
  requireThat(up && result?.workerSuccess && result.check?.status === 'completed' && result.check.conclusion === 'success' &&
    result.check.id === up.checkId && result.parent.id === up.parentId && result.parent.run_attempt === up.parentAttempt &&
    result.parent.event !== 'pull_request' && result.receipt.kind === up.kind && result.receipt.repository === r.repository &&
    result.receipt.sourceSha === r.sourceSha && result.receipt.workflowSha === r.workflowSha && result.receipt.ref === r.ref &&
    result.child?.id === up.workerRunId && !result.receipt.publication && result.rule?.deploy === true,
    'Upstream build is not the verified publication source')
  return result
}
export async function publicationUpstream(api,policy,selected) {
  const up=selected.request.publication.upstream
  requireThat(up && uuid(up.id), 'Missing authenticated upstream reference')
  const parent=await api('GET',`/actions/runs/${up.parentId}`)
  const result=await resolveCompletion(api,policy,selected.request.repository,
    {...parent,run_attempt:up.parentAttempt,queueRequestId:up.id},{retry:true})
  return assertPublicationUpstream(selected,result)
}
export function authenticatePublicationUpstream(selected,result,text) {
  assertPublicationUpstream(selected,result)
  authenticateHandoff(result,text)
}
export async function publicationArtifact(api,result,{publication=false}={}) {
  const r=result.receipt,child=result.child,workerFile=publication ? result.rule.workerWorkflow : 'sluicework-build.yml'
  requireThat(result.workerSuccess && positive(child?.id) && /^[A-Za-z0-9][A-Za-z0-9_.-]*\.yml$/.test(workerFile), 'Missing verified worker result')
  const workflow=await api('GET',`/actions/workflows/${workerFile}`)
  const run=await api('GET',`/actions/runs/${child.id}`)
  requireThat(run.workflow_id === workflow.id && run.event === 'workflow_dispatch' && run.run_attempt === 1 &&
    run.status === 'completed' && run.conclusion === 'success' && run.head_sha === r.workflowSha && run.head_branch === r.ref &&
    run.repository?.full_name === r.repository && run.head_repository?.full_name === r.repository, 'Publication artifact worker identity differs')
  const accepted=r.child
  requireThat(accepted?.id === child.id && accepted.attempt === 1 && typeof accepted.artifactName === 'string' &&
    /^[A-Za-z0-9][A-Za-z0-9_.-]{0,255}$/.test(accepted.artifactName), 'Missing authenticated artifact selection')
  const list=await api('GET',`/actions/runs/${child.id}/artifacts?per_page=100`)
  const found=list.artifacts.filter(a => a.name === accepted.artifactName)
  requireThat(list.total_count <= 100 && found.length === 1 && validArtifact(found[0],child.id,r.workflowSha,publication ? 65536 : 1024*1024*1024),
    'Publication artifact provenance, size, digest or expiry differs')
  return found[0]
}
