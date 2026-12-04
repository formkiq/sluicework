import test from 'node:test'
import assert from 'node:assert/strict'
import {mkdtempSync,rmSync,readFileSync,writeFileSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {enqueuePublication,selectedPublication,authenticatePublicationContext,publicationCurrent,writePublicationResult,verifyPublicationResult,publicationRule,assertPublicationUpstream,publicationArtifact} from './publication.mjs'
const S='a'.repeat(40), H='b'.repeat(40), ID='00000000-0000-4000-8000-000000000001'
const repository='example-org/site'
const binding={appId:55,backendId:'test',heartbeatSha:H}
const routing={version:3,placement:'prefer-local',platform:'linux-x64',machineLabel:'build-one',priority:'high',queueMinutes:15,fallbackQueueMinutes:2,fallbackRunner:{platform:'macos-arm64',machineLabel:'mac-one'}}
const manifest={version:3,dispatcher:binding,defaults:routing}
const policy={defaultBranch:'main',dispatcher:binding,coordinators:{'complete.yml':{kind:'publish',check:'publication',workerWorkflow:'publish.yml',publication:{targets:{site:'site',direct:'canary'}}}}}
function fixture(){
 const request={id:ID,repository,parentId:100,parentAttempt:1,parentWorkflow:'complete.yml',ref:'main',sourceSha:S,workflowSha:S,checkSha:S,kind:'publish',state:'running',
  workerWorkflow:'publish.yml',publication:{target:'site',upstream:{parentId:90,parentAttempt:1,kind:'site'}},attempt:{requestId:`100-1-${ID}-local`,runId:200,target:{host:'local',label:'spot-publisher',platform:'linux-arm64'}},spot:{allocation:{label:'spot-publisher',state:'running'},released:false}}
 const env={REQUEST_ID:request.attempt.requestId,GITHUB_RUN_ID:'200',GITHUB_SHA:S,SOURCE_SHA:S,GITHUB_REPOSITORY:repository,GITHUB_WORKFLOW_REF:`${repository}/.github/workflows/publish.yml@refs/heads/main`,RUNNER_ENVIRONMENT:'self-hosted'}
 const parent={id:100,workflow_id:4,path:'.github/workflows/complete.yml',run_attempt:1,status:'completed',conclusion:'success',head_sha:S,head_branch:'main',event:'workflow_dispatch',repository:{full_name:repository},head_repository:{full_name:repository}}
 const worker={id:200,workflow_id:9,head_sha:S,head_branch:'main',event:'workflow_dispatch',run_attempt:1,repository:{full_name:repository},head_repository:{full_name:repository},display_title:`Sluicework build ${env.REQUEST_ID} @ ${S}`}
 const artifact={id:44,name:'sluicework-publication-context-1',expired:false,digest:'sha256:'+'d'.repeat(64),size_in_bytes:500,workflow_run:{id:100,head_sha:S}}
 const api=async(method,path)=>{
  assert.equal(method,'GET')
  if(path.includes('check_name=Sluicework%20queue'))return{total_count:1,check_runs:[{app:{id:55},head_sha:S,external_id:`sluicework-queue-v3:100:1:${ID}`,output:{text:JSON.stringify({version:3,backendId:'test',request})}}]}
  if(path==='/actions/runs/100')return parent
  if(path==='/actions/runs/200')return worker
  if(path==='/actions/workflows/complete.yml')return{id:4}
  if(path==='/actions/workflows/publish.yml')return{id:9}
  if(path==='/actions/runs/100/artifacts?per_page=100')return{total_count:1,artifacts:[artifact]}
  if(path==='/git/ref/heads/main')return{object:{sha:S}}
  throw Error('Unexpected API '+path)
 }
 return{request,env,parent,worker,artifact,api,select:()=>selectedPublication({api,manifest,policy,env})}
}
test('publication enqueue binds identity and small context without dispatching or exporting environment',async()=>{
 const dir=mkdtempSync(join(tmpdir(),'publication-'))
 try{
  const env={GITHUB_EVENT_NAME:'workflow_dispatch',GITHUB_WORKFLOW_REF:`${repository}/.github/workflows/complete.yml@refs/heads/main`,GITHUB_REF_NAME:'main',GITHUB_SHA:S,GITHUB_RUN_ID:'100',GITHUB_RUN_ATTEMPT:'1',RUNNER_TEMP:dir,SECRET_KEY:'never-export-this'}
  const calls=[]
  const api=async(method,path,body)=>{
   calls.push([method,path])
   if(path.startsWith('/contents/'))return{content:Buffer.from(JSON.stringify(manifest)).toString('base64')}
   if(path.includes('check_name=Sluicework%20dispatcher'))return{total_count:1,check_runs:[{app:{id:55},external_id:'sluicework-dispatcher:test',status:'completed',conclusion:'neutral',head_sha:H,output:{text:JSON.stringify({version:3,backendId:'test',ready:true,at:new Date().toISOString(),publicationContract:1})}}]}
   if(path==='/git/ref/heads/main')return{object:{sha:S}}
   if(method==='POST'&&path==='/check-runs')return{id:8,...body}
   throw Error('Unexpected API '+path)
  }
  const r=await enqueuePublication({api,manifest,policy,env,id:ID,upstream:{parentId:90,parentAttempt:1,kind:'site'},context:{canary:true}})
  assert.equal(r.version,4);assert.equal(r.placement,'prefer-local')
  assert.deepEqual(r.upstream,{parentId:90,parentAttempt:1,kind:'site'})
  assert.equal(calls.filter(([m])=>m==='POST').length,1)
  assert.ok(!readFileSync(join(dir,'sluicework-publication-context.json'),'utf8').includes(env.SECRET_KEY))
  await assert.rejects(enqueuePublication({api,manifest,policy,env:{...env,GITHUB_EVENT_NAME:'pull_request'},operationKey:'one'}),/PRs/)
 }finally{rmSync(dir,{recursive:true,force:true})}
})
test('publication selection requires the exact App-authorized run and an isolated target',async()=>{
 const f=fixture();const selected=await f.select();assert.equal(selected.request.publication.target,'site')
 assert.equal(await publicationCurrent(f.api,selected),true)
 f.request.attempt.runId=0;assert.equal(await f.select(),null)
 f.request.attempt.runId=201;await assert.rejects(f.select(),/not selected/)
 f.request.attempt.runId=200;delete f.request.spot;await assert.rejects(f.select(),/isolated/)
})
test('forged, replayed and untrusted publication metadata fails before credentials',async()=>{
 for(const mutate of [f=>f.request.publication.target='other',f=>f.request.workerWorkflow='build.yml',f=>f.parent.event='pull_request',f=>f.parent.head_sha=H,f=>f.worker.run_attempt=2,f=>f.worker.head_repository.full_name='outside/site',f=>f.request.state='blocked',f=>f.request.attempt.cancelRequested=true,f=>f.artifact.expired=true,f=>delete f.artifact.digest]){
  const f=fixture();mutate(f);await assert.rejects(f.select())
 }
})
test('immutable publication context and result remain bound to source, target and selected run',async()=>{
 const f=fixture(),s=await f.select(),ctx={version:1,requestId:ID,sourceSha:S,target:'site',upstream:{kind:'site',parentAttempt:1,parentId:90},values:{canary:true}}
 assert.deepEqual(authenticatePublicationContext(s,JSON.stringify(ctx)),{canary:true})
 await assert.rejects(async()=>authenticatePublicationContext(s,JSON.stringify({...ctx,sourceSha:H})))
 const dir=mkdtempSync(join(tmpdir(),'publication-result-'))
 try{
  const value=writePublicationResult(dir,s,'published',f.env)
  const result={workerSuccess:true,child:{id:200},receipt:{repository,sourceSha:S,publication:f.request.publication}}
  assert.equal(verifyPublicationResult(dir,result).status,'published')
  writeFileSync(join(dir,'publication.json'),JSON.stringify({...value,target:'other'}));assert.throws(()=>verifyPublicationResult(dir,result))
 }finally{rmSync(dir,{recursive:true,force:true})}
})
test('build branch approval does not implicitly approve a publication branch',()=>{
 assert.throws(()=>publicationRule({...policy,additionalBranches:['release/1.0']},'complete.yml','release/1.0'))
})

test('upstream publication requires independently verified source, check and worker identity',()=>{
 const f=fixture(),selected={request:f.request}
 Object.assign(f.request.publication.upstream,{checkId:8,workerRunId:42})
 const result={workerSuccess:true,check:{id:8,status:'completed',conclusion:'success'},parent:{id:90,run_attempt:1,event:'push'},
  receipt:{kind:'site',repository,sourceSha:S,workflowSha:S,ref:'main'},child:{id:42},rule:{deploy:true}}
 assert.equal(assertPublicationUpstream(selected,result),result)
 for(const mutate of [r=>r.check.conclusion='failure',r=>r.parent.event='pull_request',r=>r.receipt.sourceSha=H,r=>r.child.id=43,r=>r.receipt.publication={},r=>r.rule.deploy=false]){
  const bad=structuredClone(result);mutate(bad);assert.throws(()=>assertPublicationUpstream(selected,bad))
 }
})
test('artifact admission rejects replacement, missing digest and expiry',async()=>{
 const f=fixture(),r={workerSuccess:true,receipt:{repository,workflowSha:S,ref:'main',child:{id:200,attempt:1,artifactName:'output'}},child:{id:200}}
 f.worker.status='completed';f.worker.conclusion='success'
 const a={...f.artifact,name:'output',workflow_run:{id:200,head_sha:S}}
 const api=async(m,p)=>p==='/actions/runs/200/artifacts?per_page=100'?{total_count:1,artifacts:[a]}:p==='/actions/workflows/sluicework-build.yml'?{id:9}:f.api(m,p)
 assert.equal((await publicationArtifact(api,r)).id,44)
 a.expired=true;await assert.rejects(publicationArtifact(api,r));a.expired=false
 delete a.digest;await assert.rejects(publicationArtifact(api,r))
})

// Completion keeps trusted selection metadata in receipt.child; child is the raw
// GitHub workflow-run response and carries no artifactName field.
test('artifact selection requires the authenticated receipt child',async()=>{
 const r={workerSuccess:true,receipt:{repository,workflowSha:S,ref:'main'},child:{id:200,artifactName:'output'}}
 const api=async(method,path)=>{
  if(path.includes('/actions/workflows/'))return {id:8}
  if(path.endsWith('/artifacts?per_page=100'))throw Error('must reject before artifact lookup')
  return {workflow_id:8,event:'workflow_dispatch',run_attempt:1,status:'completed',conclusion:'success',head_sha:S,head_branch:'main',repository:{full_name:repository},head_repository:{full_name:repository}}
 }
 await assert.rejects(publicationArtifact(api,r),/authenticated artifact selection/)
 r.receipt.child={id:201,attempt:1,artifactName:'output'}
 await assert.rejects(publicationArtifact(api,r),/authenticated artifact selection/)
})
