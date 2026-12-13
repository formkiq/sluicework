// Repository-neutral conditional-publication contract. Inputs are correlation
// hints only: the App-owned admission and exact run identity grant authority.
import { createHash } from 'node:crypto'
import { isDeepStrictEqual } from 'node:util'
import { enqueue, queueOptions } from './queue.mjs'
const positive=n=>Number.isSafeInteger(n)&&n>0
const sha=s=>typeof s==='string'&&/^[a-f0-9]{40}$/.test(s)
const uuid=s=>typeof s==='string'&&/^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(s)
const digest=s=>typeof s==='string'&&/^sha256:[a-f0-9]{64}$/.test(s)
const name=s=>typeof s==='string'&&/^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/.test(s)
const requireThat=(ok,message)=>{if(!ok)throw Error(message)}
export const hash=bytes=>'sha256:'+createHash('sha256').update(bytes).digest('hex')
async function check(api,source,label,external,appId){
  const all=[]
  for(let page=1;page<=10;page++){
    const out=await api('GET',`/commits/${source}/check-runs?check_name=${encodeURIComponent(label)}&filter=all&per_page=100&page=${page}`)
    requireThat(Number.isSafeInteger(out?.total_count)&&out.total_count>=0&&Array.isArray(out.check_runs),'Invalid publication checks')
    all.push(...out.check_runs)
    if(all.length>=out.total_count){const found=all.filter(c=>c.app?.id===appId&&c.name===label&&c.head_sha===source&&c.external_id===external)
      requireThat(found.length===1&&found[0].status==='completed'&&found[0].conclusion==='neutral'&&typeof found[0].output?.text==='string'&&found[0].output.text.length<16384,'Missing or ambiguous App-owned publication approval')
      return JSON.parse(found[0].output.text)
    }
    requireThat(out.check_runs.length>0,'Incomplete publication approval listing')
  }
  throw Error('Publication approval pagination limit exceeded')
}
export async function scheduledAdmission({api,manifest,env,intentId,target,kind='release'}){
  requireThat(env.GITHUB_EVENT_NAME==='workflow_dispatch'&&uuid(intentId)&&name(target)&&['release','manifest'].includes(kind)&&sha(env.GITHUB_SHA)&&positive(Number(env.GITHUB_RUN_ID))&&Number(env.GITHUB_RUN_ATTEMPT)===1,'Invalid conditional dispatch identity')
  const a=await check(api,env.GITHUB_SHA,'Sluicework publication admission',`sluicework-publication:${target}:${intentId}`,manifest.dispatcher.appId)
  const file=(env.GITHUB_WORKFLOW_REF||'').split('@')[0].split('/').at(-1)
  requireThat(a.version===1&&a.backendId===manifest.dispatcher.backendId&&a.target===target&&a.intentId===intentId&&a.kind===kind&&a.sourceSha===env.GITHUB_SHA&&a.workflow===file&&positive(a.repositoryId)&&positive(a.actorId),'Conditional dispatch was not selected by the App')
  if(a.runId===0){const pending=Error('Conditional dispatch selection is being persisted');pending.code='PUBLICATION_ADMISSION_PENDING';throw pending}
  requireThat(a.runId===Number(env.GITHUB_RUN_ID),'Conditional dispatch was selected for another coordinator')
  const run=await api('GET',`/actions/runs/${env.GITHUB_RUN_ID}`)
  requireThat(run.id===a.runId&&run.run_attempt===1&&run.event==='workflow_dispatch'&&run.repository?.full_name===env.GITHUB_REPOSITORY&&run.repository?.id===a.repositoryId&&run.head_repository?.full_name===env.GITHUB_REPOSITORY&&run.head_sha===a.sourceSha&&run.head_branch===env.GITHUB_REF_NAME&&run.path===`.github/workflows/${file}`&&run.actor?.id===a.actorId&&run.display_title===`Sluicework ${kind} ${intentId} @ ${a.sourceSha}`,'Conditional coordinator provenance differs')
  if(kind==='release')requireThat(uuid(a.releaseId)&&positive(a.generation)&&digest(a.manifestDigest)&&digest(a.dueDigest)&&Number.isFinite(Date.parse(a.boundary)),'Invalid conditional release boundary')
  return a
}
export async function enqueueScheduled({api,manifest,policy,env,intentId,target}){
  const a=await waitForScheduledAdmission({api,manifest,env,intentId,target})
  const config=queueOptions(env,manifest.defaults)
  requireThat(config&&a.sourceSha===env.GITHUB_SHA,'Missing protected placement policy')
  config.sha=env.GITHUB_SHA;config.workflowSha=env.GITHUB_SHA
  const current=await api('GET',`/git/ref/heads/${env.GITHUB_REF_NAME.split('/').map(encodeURIComponent).join('/')}`)
  requireThat(current.object?.sha===a.sourceSha,'Conditional source moved before admission')
  const conditional={version:1,target,intentId,releaseId:a.releaseId,generation:a.generation,manifestDigest:a.manifestDigest,dueDigest:a.dueDigest}
  return enqueue({api,manifest,policy,env,event:{},config,ref:env.GITHUB_REF_NAME,conditional})
}
export async function waitForScheduledAdmission(args,{sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms)),attempts=40}={}){
 for(let attempt=0;attempt<attempts;attempt++){try{return await scheduledAdmission(args)}catch(error){if(error.code!=='PUBLICATION_ADMISSION_PENDING'||attempt===attempts-1)throw error;await sleep(2000)}}
 throw Error('Conditional admission did not become available')
}
export async function acceptedIndex(api,manifest,source,target){
  const value=await check(api,source,'Sluicework publication index',`sluicework-publication-index:${target}`,manifest.dispatcher.appId)
  requireThat(value.version===1&&value.backendId===manifest.dispatcher.backendId&&value.sourceSha===source&&value.target===target&&positive(value.generation)&&digest(value.manifestDigest),'Invalid durable publication index acknowledgment')
  return value
}
export function publicationEvidence({selected,index,bundle,inventoryBytes,artifact,env}){
  const r=selected.request, p=r.publication, inventory=JSON.parse(inventoryBytes)
  requireThat(p&&r.sourceSha===env.GITHUB_SHA&&Number(env.GITHUB_RUN_ID)===r.attempt.runId&&index.sourceSha===r.sourceSha&&index.target===p.target,'Publication evidence belongs to another selection')
  requireThat(bundle.version===1&&bundle.sourceSha===r.sourceSha&&bundle.workflowSha===r.workflowSha&&bundle.inventoryDigest===hash(inventoryBytes)&&Number.isFinite(Date.parse(bundle.renderedAt)),'Missing source-bound render evidence')
  requireThat(inventory.schemaVersion===1&&inventory.sourceSha===r.sourceSha&&inventory.target===p.target&&inventory.renderedAt===bundle.renderedAt&&Array.isArray(inventory.entries)&&inventory.entries.length<=10000,'Inventory differs from verified bundle')
  requireThat(positive(artifact?.id)&&digest(artifact.digest)&&artifact.expired===false&&artifact.workflow_run?.id===(p.upstream?.workerRunId||r.attempt.runId)&&artifact.workflow_run?.head_sha===r.sourceSha,'Unverified publication bundle artifact')
  const c=r.conditional
  if(c)requireThat(c.generation===index.generation&&c.manifestDigest===index.manifestDigest&&c.target===p.target,'Publication intent changed after build')
  return {version:2,operationKey:p.operationKey||'',requestId:c?.releaseId||r.id,target:p.target,sourceSha:r.sourceSha,workflowSha:r.workflowSha,workerRunId:r.attempt.runId,artifactId:artifact.id,artifactDigest:artifact.digest,renderedAt:bundle.renderedAt,inventoryDigest:bundle.inventoryDigest,liveRevision:r.sourceSha,generation:index.generation,manifestDigest:index.manifestDigest,dueDigest:c?.dueDigest||hash(Buffer.alloc(0))}
}
export function sameConditional(a,b){return isDeepStrictEqual(a,b)}
