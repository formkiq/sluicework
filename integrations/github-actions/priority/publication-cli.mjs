// Repository integrations vendor this file beside publication.mjs and their
// existing github-api.mjs. All workflow outputs are bounded single-line values.
import {appendFileSync,readFileSync,writeFileSync,existsSync} from 'node:fs'
import {join} from 'node:path'
import {githubAPI} from './github-api.mjs'
import {resolveCompletion} from './events.mjs'
import {acceptedIndex,publicationEvidence} from './conditional.mjs'
import {enqueuePublication,selectedPublication,authenticatePublicationContext,publicationCurrent,
  writePublicationResult,verifyPublicationResult,publicationUpstream,authenticatePublicationUpstream,publicationArtifact} from './publication.mjs'
const env=process.env, mode=process.argv[2]
const api=githubAPI({token:env.GH_TOKEN,repository:env.GITHUB_REPOSITORY})
const policy=JSON.parse(readFileSync('.github/sluicework-events.json','utf8'))
const manifest=JSON.parse(readFileSync('.github/sluicework.json','utf8'))
const state=join(env.RUNNER_TEMP,'sluicework-publication-selected.json')
const upstreamState=join(env.RUNNER_TEMP,'sluicework-publication-upstream.json')
function output(values) {
  for (const [k,v] of Object.entries(values)) {
    if (/[\r\n]/.test(String(v)) || String(v).length>300) throw Error('Unsafe publication output')
    appendFileSync(env.GITHUB_OUTPUT,`${k}=${v}\n`)
  }
}
const load=()=>JSON.parse(readFileSync(state,'utf8'))
try {
  if (mode==='enqueue') {
    const upstream=env.UPSTREAM_PARENT_ID ? {parentId:Number(env.UPSTREAM_PARENT_ID),parentAttempt:Number(env.UPSTREAM_PARENT_ATTEMPT),kind:env.UPSTREAM_KIND}:undefined
    let conditional
    if(upstream){const parent=await api('GET',`/actions/runs/${upstream.parentId}`);const result=await resolveCompletion(api,policy,env.GITHUB_REPOSITORY,{...parent,run_attempt:upstream.parentAttempt},{retry:true});if(!result?.workerSuccess||result.receipt.kind!==upstream.kind)throw Error('Upstream completion is not authenticated');conditional=result.receipt.conditional}
    await enqueuePublication({api,manifest,policy,env,upstream,operationKey:env.OPERATION_KEY || undefined,
      conditional,context:JSON.parse(env.PUBLICATION_CONTEXT || '{}')})
  } else if (mode==='select' || mode==='inspect') {
    let selected
    // The dispatcher persists the returned run ID before publishing its receipt.
    // A worker may start during that short visibility interval.
    for(let i=0;i<20;i++) {
      selected=await selectedPublication({api,manifest,policy,env,managementOnly:mode==='inspect'})
      if(selected) break
      await new Promise(resolve=>setTimeout(resolve,2000))
    }
    if(!selected) throw Error('Dispatcher selection is not yet visible; refuse publication')
    writeFileSync(state,JSON.stringify(selected),{mode:0o600})
    const r=selected.request
    output({context_artifact_id:selected.contextArtifact.id,parent_id:r.parentId,target:r.publication.target,
      source_sha:r.sourceSha,branch:r.ref,upstream_kind:r.publication.upstream?.kind || ''})
  } else if(mode==='context') {
    const values=authenticatePublicationContext(load(),readFileSync('.publication-context/sluicework-publication-context.json','utf8'))
    if(values.canary !== undefined && typeof values.canary !== 'boolean') throw Error('Invalid canary context')
    output({canary:values.canary === true})
    // Repository-specific scripts validate their typed context before using it.
    writeFileSync(join(env.RUNNER_TEMP,'sluicework-publication-values.json'),JSON.stringify(values),{mode:0o600})
  } else if(mode==='upstream') {
    const selected=load(),result=await publicationUpstream(api,policy,selected)
    const artifact=await publicationArtifact(api,result)
    writeFileSync(upstreamState,JSON.stringify(result),{mode:0o600})
    output({parent_id:result.parent.id,parent_artifact_id:result.parentArtifact.id,build_run_id:result.child.id,
      artifact_id:artifact.id,source_sha:result.receipt.sourceSha,kind:result.receipt.kind})
  } else if(mode==='authenticate-upstream') {
    authenticatePublicationUpstream(load(),JSON.parse(readFileSync(upstreamState,'utf8')),readFileSync('.handoff/sluicework-request.json','utf8'))
  } else if(mode==='current') {
    // Re-read the App selection immediately before credentials and production writes.
    const selected=await selectedPublication({api,manifest,policy,env})
    if(!selected) throw Error('Publication selection disappeared')
    const current=await publicationCurrent(api,selected)
    output({current})
    writeFileSync(state,JSON.stringify({...selected,publicationCurrent:current}),{mode:0o600})
  } else if(mode==='evidence') {
    const selected=load(),index=await acceptedIndex(api,manifest,selected.request.sourceSha,selected.request.publication.target)
    const upstream=JSON.parse(readFileSync(upstreamState,'utf8'))
    const artifact=await publicationArtifact(api,upstream)
    const evidence=publicationEvidence({selected,index,artifact,env,bundle:JSON.parse(readFileSync(env.PUBLICATION_BUNDLE_MANIFEST,'utf8')),inventoryBytes:readFileSync(env.PUBLICATION_INVENTORY)})
    writeFileSync(join(env.RUNNER_TEMP,'sluicework-publication-evidence.json'),JSON.stringify(evidence),{mode:0o600})
  } else if(mode==='result') {
    const selected=load()
    if(typeof selected.publicationCurrent !== 'boolean') throw Error('Missing pre-publication freshness decision')
    const file=join(env.RUNNER_TEMP,'sluicework-publication-evidence.json')
    writePublicationResult('.publication-result',selected,selected.publicationCurrent?'published':'superseded',env,existsSync(file)?JSON.parse(readFileSync(file,'utf8')):undefined)
  } else if(mode==='verify-result') {
    const result=JSON.parse(readFileSync(join(env.RUNNER_TEMP,'sluicework-completion.json'),'utf8'))
    const value=verifyPublicationResult('.verified-build',result)
    result.publicationStatus=value.status
    writeFileSync(join(env.RUNNER_TEMP,'sluicework-completion.json'),JSON.stringify(result),{mode:0o600})
    output({publication_status:value.status})
  } else if(mode==='artifact') {
    const result=JSON.parse(readFileSync(join(env.RUNNER_TEMP,'sluicework-completion.json'),'utf8'))
    const artifact=await publicationArtifact(api,result,{publication:true})
    output({artifact_id:artifact.id,artifact_digest:artifact.digest})
  } else throw Error('Unknown publication command')
} catch(error) {console.error(error.message);process.exitCode=1}
