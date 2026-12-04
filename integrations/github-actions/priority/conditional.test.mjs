import test from 'node:test'
import assert from 'node:assert/strict'
import {scheduledAdmission,waitForScheduledAdmission,acceptedIndex,publicationEvidence,hash} from './conditional.mjs'
const source='a'.repeat(40),intentId='00000000-0000-4000-8000-000000000001',releaseId='00000000-0000-4000-8000-000000000002'
const env={GITHUB_EVENT_NAME:'workflow_dispatch',GITHUB_SHA:source,GITHUB_REPOSITORY:'example-org/site',GITHUB_RUN_ID:'101',GITHUB_RUN_ATTEMPT:'1',GITHUB_REF_NAME:'main',GITHUB_WORKFLOW_REF:`example-org/site/.github/workflows/main.yml@refs/heads/main`}
const manifest={dispatcher:{appId:55,backendId:'example-backend'}}
const admission={version:1,backendId:'example-backend',repositoryId:100001,target:'site',sourceSha:source,intentId,kind:'release',runId:101,workflow:'main.yml',actorId:200001,releaseId,generation:1,manifestDigest:hash(Buffer.from('manifest')),dueDigest:hash(Buffer.from('occurrences')),boundary:'2030-06-10T00:00:00Z'}
const run={id:101,run_attempt:1,event:'workflow_dispatch',repository:{id:100001,full_name:env.GITHUB_REPOSITORY},head_repository:{full_name:env.GITHUB_REPOSITORY},head_sha:source,head_branch:'main',path:'.github/workflows/main.yml',actor:{id:200001},display_title:`Sluicework release ${intentId} @ ${source}`}
const check=(value=admission)=>({name:'Sluicework publication admission',app:{id:55},head_sha:source,external_id:`sluicework-publication:site:${intentId}`,status:'completed',conclusion:'neutral',output:{text:JSON.stringify(value)}})
function api({checks=[check()],selectedRun=run}={}){return async(method,path)=>{assert.equal(method,'GET');if(path.startsWith('/actions/runs/'))return selectedRun;return {total_count:checks.length,check_runs:checks}}}
test('scheduled build requires exact App-owned approval and automation coordinator identity',async()=>{
 assert.deepEqual(await scheduledAdmission({api:api(),manifest,env,intentId,target:'site'}),admission)
 for(const checks of [[],[check(),check()],[{...check(),app:{id:99}}],[{...check(),head_sha:'b'.repeat(40)}],[check({...admission,runId:102})],[check({...admission,backendId:'other'})]])await assert.rejects(scheduledAdmission({api:api({checks}),manifest,env,intentId,target:'site'}))
 for(const selectedRun of [{...run,actor:{id:999}},{...run,run_attempt:2},{...run,event:'pull_request'},{...run,path:'.github/workflows/unapproved.yml'},{...run,head_sha:'b'.repeat(40)},{...run,head_repository:{full_name:'example-org/fork'}}])await assert.rejects(scheduledAdmission({api:api({selectedRun}),manifest,env,intentId,target:'site'}))
})
test('opaque input alone and arbitrary bot or manual executions grant no publication authority',async()=>{
 for(const changed of [{...env,GITHUB_EVENT_NAME:'push'},{...env,GITHUB_RUN_ATTEMPT:'2'},{...env,GITHUB_RUN_ID:'102'}])await assert.rejects(scheduledAdmission({api:api(),manifest,env:changed,intentId,target:'site'}))
 await assert.rejects(scheduledAdmission({api:api(),manifest,env,intentId:'not-an-intent',target:'site'}))
})
test('durable index acknowledgment is separate from transport artifact existence',async()=>{
 const index={version:1,backendId:'example-backend',target:'site',generation:1,sourceSha:source,manifestDigest:admission.manifestDigest}
 const value={...check(index),name:'Sluicework publication index',external_id:'sluicework-publication-index:site'}
 assert.deepEqual(await acceptedIndex(api({checks:[value]}),manifest,source,'site'),index)
 await assert.rejects(acceptedIndex(api({checks:[{...value,output:{text:JSON.stringify({...index,generation:0})}}]}),manifest,source,'site'))
})
test('publication evidence binds selected worker, exact artifact and the freshly rendered inventory',()=>{
 const conditional={version:1,target:'site',releaseId,generation:1,manifestDigest:admission.manifestDigest,dueDigest:admission.dueDigest}
 const selected={request:{id:'ordinary',sourceSha:source,workflowSha:source,attempt:{runId:201},publication:{target:'site',operationKey:intentId,upstream:{workerRunId:151}},conditional}}
 const inventoryBytes=Buffer.from(JSON.stringify({schemaVersion:1,repositoryId:100001,target:'site',sourceSha:source,renderedAt:'2030-06-10T00:01:00.000Z',entries:[]}))
 const bundle={version:1,sourceSha:source,workflowSha:source,renderedAt:'2030-06-10T00:01:00.000Z',inventoryDigest:hash(inventoryBytes)}
 const index={...conditional,sourceSha:source},artifact={id:301,digest:hash(Buffer.from('ZIP')),expired:false,workflow_run:{id:151,head_sha:source}}
 const args={selected,index,bundle,inventoryBytes,artifact,env:{...env,GITHUB_RUN_ID:'201'}}
 const e=publicationEvidence(args);assert.equal(e.version,2);assert.equal(e.requestId,releaseId);assert.equal(e.artifactDigest,artifact.digest);assert.equal(e.operationKey,intentId)
 for(const changed of [{artifact:{...artifact,expired:true}},{artifact:{...artifact,workflow_run:{id:999,head_sha:source}}},{inventoryBytes:Buffer.from('{}')},{index:{...index,generation:2}},{bundle:{...bundle,inventoryDigest:hash(Buffer.from('tampered'))}},{env:{...env,GITHUB_RUN_ID:'202'}}])assert.throws(()=>publicationEvidence({...args,...changed}))
})

test('admission retries only the short durable-selection visibility interval',async()=>{
 let reads=0,sleeps=0
 const request=async(method,path)=>{
  if(path.startsWith('/actions/runs/'))return run
  reads++;return {total_count:1,check_runs:[check({...admission,runId:reads===1?0:101})]}
 }
 const value=await waitForScheduledAdmission({api:request,manifest,env,intentId,target:'site'},{attempts:2,sleep:async()=>{sleeps++}})
 assert.equal(value.runId,101);assert.equal(sleeps,1)
 sleeps=0
 await assert.rejects(waitForScheduledAdmission({api:async()=>{throw Object.assign(Error('rejected'),{status:429})},manifest,env,intentId,target:'site'},{attempts:2,sleep:async()=>{sleeps++}}),error=>error.status===429)
 assert.equal(sleeps,0)
})
