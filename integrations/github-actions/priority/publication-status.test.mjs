import test from 'node:test'
import assert from 'node:assert/strict'
import { reportPublicationStatus } from './publication-status.mjs'
function fixture() {
 const sha='a'.repeat(40),id='00000000-0000-4000-8000-000000000001',fingerprint='b'.repeat(64)
 const binding={appId:55,backendId:'test'},policy={defaultBranch:'main',dispatcher:binding,coordinators:{'publish-request.yml':{kind:'publish',check:'Publication',publication:{targets:{direct:'website'}}}}}
 const request={id,repository:'example-org/site',parentId:100,parentAttempt:1,parentWorkflow:'publish-request.yml',kind:'publish',checkId:8,checkSha:sha,sourceSha:sha,state:'queued',publication:{target:'website'},publicationNotice:{current:fingerprint,title:'Publication blocked: target reserved',summary:'Target website is reserved by request other, since an earlier timestamp. Required action: inspect and reconcile the blocking request.'}}
 const check={id:8,name:'Publication',head_sha:sha,external_id:`sluicework-v3:100:1:${id}`,app:{slug:'github-actions'},status:'in_progress'}
 const receipt={id:9,name:'Sluicework queue',head_sha:sha,external_id:`sluicework-queue-v3:100:1:${id}`,app:{id:55}}
 const env={REQUEST_ID:id,SOURCE_SHA:sha,PARENT_RUN_ID:'100',PARENT_ATTEMPT:'1',STATUS_FINGERPRINT:fingerprint,GITHUB_REPOSITORY:request.repository,GITHUB_REF_NAME:'main',GITHUB_EVENT_NAME:'workflow_dispatch'}
 const updates=[];let reads=0
 const f={request,check,receipt,env,updates,beforeRead:()=>{}}
 f.run=()=>reportPublicationStatus({policy,manifest:{dispatcher:binding},env,api:async(method,path,body)=>{
  if(method==='PATCH'){updates.push({path,body});return{}}
  if(path==='/check-runs/8')return check
  assert.match(path,/\/commits\/[a-f0-9]+\/check-runs/)
  f.beforeRead(++reads)
  return{total_count:1,check_runs:[{...receipt,output:{text:JSON.stringify({version:3,backendId:'test',request})}}]}
 }})
 return f
}
test('event-driven callback reports the authenticated blocker on the original Actions check',async()=>{
 const f=fixture();assert.equal(await f.run(),true);assert.equal(f.updates.length,1)
 assert.equal(f.updates[0].path,'/check-runs/8');assert.match(f.updates[0].body.output.summary,/reserved.*Required action/)
 assert.equal(f.updates[0].body.status,'in_progress');assert.equal(f.updates[0].body.conclusion,undefined)
})
test('forged callback or original check identity cannot change publication status',async()=>{
 for(const mutate of [f=>f.receipt.app.id=56,f=>f.request.sourceSha='c'.repeat(40),f=>f.check.external_id='other',f=>f.check.app.slug='other-app',f=>f.request.publication.target='other',f=>f.env.GITHUB_REF_NAME='untrusted']){
  const f=fixture();mutate(f);await assert.rejects(f.run());assert.equal(f.updates.length,0)
 }
})
test('obsolete and late callbacks are no-ops and never overwrite completion',async()=>{
 const stale=fixture();stale.request.publicationNotice.current='c'.repeat(64);assert.equal(await stale.run(),false)
 const late=fixture();late.beforeRead=n=>{if(n===2)late.request.publicationNotice.current='c'.repeat(64)};assert.equal(await late.run(),false)
 const completed=fixture();completed.check.status='completed';assert.equal(await completed.run(),false)
 assert.equal(stale.updates.length+late.updates.length+completed.updates.length,0)
})
test('only an App-attested audited abandonment may close the check without worker completion',async()=>{
 const f=fixture();f.request.state='failed';f.request.conclusion='cancelled';assert.equal(await f.run(),false)
 f.request.publicationReconciled=true;assert.equal(await f.run(),true);assert.equal(f.updates[0].body.conclusion,'cancelled')
})
test('rejected publication with no selected attempt closes as failure without a worker artifact',async()=>{
 const f=fixture();f.request.state='failed';f.request.conclusion='failure'
 assert.equal(await f.run(),true);assert.equal(f.updates[0].body.status,'completed');assert.equal(f.updates[0].body.conclusion,'failure')
 const selected=fixture();selected.request.state='failed';selected.request.conclusion='failure';selected.request.attempt={requestId:'selected',runId:42}
 assert.equal(await selected.run(),false);assert.equal(selected.updates.length,0)
 const success=fixture();success.request.state='completed';success.request.conclusion='success'
 assert.equal(await success.run(),false);assert.equal(success.updates.length,0)
})
