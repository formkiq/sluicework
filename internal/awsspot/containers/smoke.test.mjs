import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, realpath, readFile, writeFile, rm } from 'node:fs/promises'
import path from 'node:path'
import os from 'node:os'
import { spawnSync } from 'node:child_process'
import { prepareSmoke } from '../../../examples/actions-container-spot/prepare-smoke.mjs'
import { verifyPosts } from '../../../examples/actions-container-spot/smoke/post-check/verify.mjs'
const image = `example.invalid/approved/smoke@sha256:${'a'.repeat(64)}`
const images = { jobImage: image, dockerfileBaseImage: image, actionImage: image, runtimeImage: image }
test('smoke rendering pins all images, retains separate package fixture, and never overwrites', async t => {
  const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'sw-smoke-')));t.after(()=>rm(root,{recursive:true,force:true}))
  await assert.rejects(prepareSmoke({ ...images, jobImage: 'example.invalid/image:latest' },`${root}/bad`),/digest-pinned/)
  await prepareSmoke(images,`${root}/fixture`)
  for (const file of ['worker.fragment.yml','dockerfile-action/Dockerfile','image-action/action.yml','completion.fragment.yml']) {
    const source=await readFile(`${root}/fixture/${file}`,'utf8');assert.ok(source.includes(image));assert.ok(!source.includes('REVIEWED_'))
  }
  const worker=await readFile(`${root}/fixture/worker.fragment.yml`,'utf8')
  assert.ok(!/dnf install|apt-get|setup-node/.test(worker))
  assert.ok(worker.indexOf('Register the last post-job verifier')<worker.indexOf('id: dockerfile'))
  assert.ok(worker.includes('if-no-files-found: error') && worker.includes('path: sluicework-smoke-bundle/') && !worker.includes('.sluicework-bundle'))
  assert.ok(worker.includes('continue-on-error: true')&&worker.includes('FAILURE_OUTCOME'))
  const dependency = await readFile('examples/actions-container-spot/job.fragment.yml','utf8')
  assert.ok(dependency.includes('dnf install') && dependency.includes('if-no-files-found: error') && !dependency.includes('.sluicework-bundle'))
  await assert.rejects(prepareSmoke(images,`${root}/fixture`),/EEXIST/)
})
test('private job credentials and all four pins are isolated to their intended fixture files', async t => {
  const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'sw-private-smoke-')));t.after(()=>rm(root,{recursive:true,force:true}))
  const pins = {
    jobImage:`private.example.invalid/trial/job@sha256:${'a'.repeat(64)}`,
    dockerfileBaseImage:`public.example.invalid/trial/base@sha256:${'b'.repeat(64)}`,
    actionImage:`public.example.invalid/trial/action@sha256:${'c'.repeat(64)}`,
    runtimeImage:`public.example.invalid/trial/runtime@sha256:${'d'.repeat(64)}`,
    jobCredentials:true
  }
  await prepareSmoke(pins,`${root}/private`)
  const worker=await readFile(`${root}/private/worker.fragment.yml`,'utf8')
  assert.ok(worker.includes(pins.jobImage) && worker.includes('${{ secrets.SMOKE_REGISTRY_USERNAME }}') && worker.includes('${{ secrets.SMOKE_REGISTRY_PASSWORD }}'))
  for (const [file,ref] of [['dockerfile-action/Dockerfile',pins.dockerfileBaseImage],['image-action/action.yml',pins.actionImage],['completion.fragment.yml',pins.runtimeImage]]) {
    const text=await readFile(`${root}/private/${file}`,'utf8')
    assert.ok(text.includes(ref) && !text.includes(pins.jobImage) && !text.includes('SMOKE_REGISTRY_'))
  }
  await prepareSmoke({...pins,jobCredentials:false},`${root}/anonymous`)
  assert.ok(!(await readFile(`${root}/anonymous/worker.fragment.yml`,'utf8')).includes('\n      credentials:'))
  for(const field of ['jobImage','dockerfileBaseImage','actionImage','runtimeImage']) {
    await assert.rejects(prepareSmoke({...pins,[field]:'example.invalid/mutable:latest'},`${root}/bad-${field}`),/digest-pinned/)
  }
  await assert.rejects(prepareSmoke({...pins,password:'synthetic-secret'},`${root}/literal`),/Explicit/)
  const args=['examples/actions-container-spot/prepare-smoke.mjs','--job-image',pins.jobImage,'--dockerfile-base-image',pins.dockerfileBaseImage,'--action-image',pins.actionImage,'--runtime-image',pins.runtimeImage,'--job-credentials','--output',`${root}/cli`]
  const result=spawnSync(process.execPath,args,{encoding:'utf8'})
  assert.equal(result.status,0,result.stderr)
  assert.equal(await readFile(`${root}/cli/worker.fragment.yml`,'utf8'),worker)
})
test('post verifier requires every main/post action marker, including expected-failure cleanup',async t=>{
 const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'sw-post-')));t.after(()=>rm(root,{recursive:true,force:true}))
 const write=ids=>writeFile(`${root}/smoke-action-post.jsonl`,ids.map(id=>JSON.stringify({id,post:true})).join('\n')+'\n')
 await write(['dockerfile-success','image-success']);await assert.rejects(verifyPosts(root),/incomplete/)
 await write(['dockerfile-success','image-success','dockerfile-failure']);await verifyPosts(root)
 await write(['dockerfile-success','image-success','image-success']);await assert.rejects(verifyPosts(root),/incomplete/)
})

test('console IAM is opt-in and constrained to fleet-tagged instance ARNs',async()=>{
 const template=JSON.parse(await readFile('infrastructure/priority-queue/spot.json','utf8'))
 assert.equal(template.Parameters.HookDiagnosticsConsole.Default,'false')
 const statements=Object.values(template.Resources).flatMap(r=>r.Properties?.PolicyDocument?.Statement||[])
 const entry=statements.find(s=>s['Fn::If']?.[0]==='HookConsoleEnabled')
 assert.ok(entry)
 const policy=entry['Fn::If'][1]
 assert.deepEqual(policy.Action,['ec2:GetConsoleOutput'])
 assert.ok(policy.Resource['Fn::Sub'].endsWith(':instance/*'))
 assert.deepEqual(policy.Condition.StringEquals['ec2:ResourceTag/sluicework:backend'],{Ref:'BackendId'})
})

test('console collection has an opt-in separate Lambda and invocation budget',async()=>{
 const t=JSON.parse(await readFile('infrastructure/priority-queue/service.json','utf8'))
 assert.equal(t.Parameters.HookDiagnosticsConsole.Default,'false')
 const main=t.Resources.Dispatcher.Properties,collector=t.Resources.HookDiagnosticCollector
 assert.equal(collector.Condition,'HookDiagnosticsEnabled')
 assert.equal(collector.Properties.Environment.Variables.SLUICEWORK_HOOK_DIAGNOSTICS_ONLY,'1')
 assert.ok(!('GITHUB_KEY_SECRET_ARN' in collector.Properties.Environment.Variables))
 assert.equal(collector.Properties.ReservedConcurrentExecutions,1)
 assert.equal(collector.Properties.Timeout,55)
 assert.equal(main.ReservedConcurrentExecutions,1)
 const target=t.Resources.Clock.Properties.Targets.find(x=>x['Fn::If']?.[0]==='HookDiagnosticsEnabled')['Fn::If'][1]
 assert.deepEqual(target.Arn,{'Fn::GetAtt':['HookDiagnosticCollector','Arn']})
})

test('active capture wakes on key-only fleet changes without exporting private state into events', async () => {
 const t=JSON.parse(await readFile('infrastructure/priority-queue/service.json','utf8'))
 assert.deepEqual(t.Resources.Queue.Properties.StreamSpecification['Fn::If'][1],{StreamViewType:'KEYS_ONLY'})
 const stream=t.Resources.HookDiagnosticStream
 assert.equal(stream.Condition,'HookDiagnosticsEnabled')
 assert.deepEqual(stream.Properties.EventSourceArn,{'Fn::GetAtt':['Queue','StreamArn']})
 assert.equal(stream.Properties.MaximumBatchingWindowInSeconds,0)
 assert.ok(stream.Properties.FilterCriteria.Filters[0].Pattern.includes('spot-fleet:'))
 const policy=t.Resources.Role.Properties.Policies[0].PolicyDocument.Statement.find(s=>s['Fn::If']?.[1]?.Action?.includes('dynamodb:GetRecords'))['Fn::If'][1]
 assert.deepEqual(policy.Resource,{'Fn::GetAtt':['Queue','StreamArn']})
})

test('acknowledged delivery is default-off and grants only allocation stream writes', async()=>{
 const t=JSON.parse(await readFile('infrastructure/priority-queue/spot.json','utf8'))
 assert.equal(t.Parameters.HookDiagnosticsDelivery.Default,'false')
 assert.equal(t.Resources.HookDeliveryWriterRole.Condition,'HookDeliveryEnabled')
 const role=t.Resources.HookDeliveryWriterRole.Properties
 assert.equal(role.MaxSessionDuration,3600)
 const statement=role.Policies[0].PolicyDocument.Statement[0]
 assert.deepEqual(statement.Action,['logs:PutLogEvents'])
 assert.equal(statement.Resource['Fn::Sub'],'${HookDiagnosticsLogGroupArn}:log-stream:sluicework-hooks/${BackendId}/*')
 const trust=role.AssumeRolePolicyDocument.Statement[0]
 assert.deepEqual(trust.Action,'sts:AssumeRole')
 assert.ok(trust.Principal.AWS['Fn::Sub'].endsWith(':role/${DispatcherRoleName}'))
 const setup=t.Resources.HookDeliveryDispatcherPermissions.Properties.PolicyDocument.Statement
 assert.deepEqual(setup.filter(v=>v.Action).map(v=>v.Action),[['logs:CreateLogStream','logs:GetLogEvents'],['sts:AssumeRole']])
 assert.equal(setup[0].Resource['Fn::Sub'],'${HookDiagnosticsLogGroupArn}:log-stream:sluicework-hooks/${BackendId}/*')
 assert.equal(t.Parameters.WorkerLifecycleDelivery.Default,'false')
 const imageGuard=t.Rules.HookDeliveryHasDestinationAndImage.Assertions[1].Assert['Fn::Or']
 assert.deepEqual(imageGuard[0],{'Fn::Not':[{'Fn::Equals':[{Ref:'ContainerImageId'},'']}]})
 assert.deepEqual(imageGuard[1],{'Fn::And':[{'Fn::Equals':[{Ref:'WorkerLifecycleDelivery'},'true']},{'Fn::Not':[{'Fn::Equals':[{Ref:'X64ImageId'},'']}]}]})
 assert.ok(!Object.values(t.Resources).some(v=>v.Type==='AWS::IAM::InstanceProfile'||v.Type==='AWS::Logs::LogGroup'))
 const service=JSON.parse(await readFile('infrastructure/priority-queue/service.json','utf8'))
 assert.equal(service.Resources.Logs.Properties.RetentionInDays,14)
 assert.ok(service.Outputs.PrivateLogGroupArn.Value['Fn::Sub'].endsWith(':log-group:${Logs}'))
})


test('full-lifetime credential permissions are explicit, duration-bounded and retain stream scope', async()=>{
 const t=JSON.parse(await readFile('infrastructure/priority-queue/spot.json','utf8'))
 assert.equal(t.Parameters.HookDeliveryCredentialMode.Default,'assume-role-v1')
 assert.deepEqual(t.Parameters.HookDeliveryCredentialMode.AllowedValues,['assume-role-v1','scoped-session-v1'])
 assert.deepEqual(t.Conditions.ScopedHookDelivery,{'Fn::And':[{Condition:'HookDeliveryEnabled'},{'Fn::Equals':[{Ref:'HookDeliveryCredentialMode'},'scoped-session-v1']}]})
 const branches=t.Resources.HookDeliveryDispatcherPermissions.Properties.PolicyDocument.Statement.filter(v=>v['Fn::If'])
 assert.equal(branches.length,2)
 for(const conditional of branches){ assert.equal(conditional['Fn::If'][0],'ScopedHookDelivery');assert.deepEqual(conditional['Fn::If'][2],{Ref:'AWS::NoValue'}) }
 const write=branches[0]['Fn::If'][1],scoped=branches[1]['Fn::If'][1]
 assert.deepEqual(write.Action,['logs:PutLogEvents'])
 assert.equal(write.Resource['Fn::Sub'],'${HookDiagnosticsLogGroupArn}:log-stream:sluicework-hooks/${BackendId}/*')
 assert.deepEqual(scoped.Action,['sts:GetScopedCredentials']);assert.equal(scoped.Resource,'*')
 assert.equal(scoped.Condition.NumericLessThanEquals['sts:DurationSeconds'],182*60)
 assert.equal(scoped.Condition.Null['sts:DurationSeconds'],'false')
 assert.ok(!Object.values(t.Resources).some(v=>v.Type==='AWS::IAM::InstanceProfile'))
})

test('full-lifetime native ARM delivery requires its explicit mode and private destination', async()=>{
 const t=JSON.parse(await readFile('infrastructure/priority-queue/spot.json','utf8'))
 const evaluate=(value,parameters)=>{
  if(typeof value!=='object'||value===null)return value
  if(value.Ref)return parameters[value.Ref]
  if(value['Fn::Equals']){const [a,b]=value['Fn::Equals'];return evaluate(a,parameters)===evaluate(b,parameters)}
  if(value['Fn::Not'])return !evaluate(value['Fn::Not'][0],parameters)
  if(value['Fn::And'])return value['Fn::And'].every(v=>evaluate(v,parameters))
  if(value['Fn::Or'])return value['Fn::Or'].some(v=>evaluate(v,parameters))
  throw Error('unrecognized rule fixture')
 }
 const base={ArmImageId:'ami-00000000000000001',X64ImageId:'',ContainerImageId:'',WorkerLifecycleDelivery:'true',HookDeliveryCredentialMode:'scoped-session-v1',HookDiagnosticsLogGroupArn:'arn:aws:logs:us-east-1:123456789012:log-group:/example/private'}
 const accepted=p=>t.Rules.HookDeliveryHasDestinationAndImage.Assertions.every(v=>evaluate(v.Assert,p))
 assert.equal(accepted(base),true)
 for(const change of [{HookDeliveryCredentialMode:'assume-role-v1'},{WorkerLifecycleDelivery:'false'},{HookDiagnosticsLogGroupArn:''},{ArmImageId:''}])assert.equal(accepted({...base,...change}),false)
})
