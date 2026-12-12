// Small authenticated metadata operations. The render command produces a fresh
// site in an empty directory; publishing still belongs to the protected worker.
import {readFileSync,writeFileSync,mkdirSync,readdirSync} from 'node:fs'
import {execFileSync} from 'node:child_process'
import {join,resolve} from 'node:path'
import {githubAPI} from './github-api.mjs'
import {waitForScheduledAdmission} from './conditional.mjs'
import {generateHugoManifest,buildPublicationInventory,verifyRenderedInventory} from './hugo-publication.mjs'
const env=process.env,mode=process.argv[2]
function mainConfig(){
 const policy=JSON.parse(readFileSync('.github/sluicework-publication.json','utf8'))
 const event=env.GITHUB_EVENT_PATH?JSON.parse(readFileSync(env.GITHUB_EVENT_PATH,'utf8')):{}
 const name=env.PUBLICATION_TARGET||event.inputs?.sluicework_publication_target
 const matches=policy.targets?.filter(t=>t.target===name)||[]
 if(policy.schemaVersion!==1||matches.length!==1)throw Error('Select exactly one reviewed publication target')
 const target={...matches[0],repository:env.GITHUB_REPOSITORY,repositoryId:Number(env.GITHUB_REPOSITORY_ID)}
 if(!Number.isSafeInteger(target.repositoryId)||target.repositoryId<=0||target.ref!==env.GITHUB_REF_NAME||env.GITHUB_EVENT_NAME==='pull_request')throw Error('Only the configured protected-branch source can produce publication metadata')
 const head=execFileSync('git',['--no-replace-objects','rev-parse','HEAD'],{encoding:'utf8',stdio:['ignore','pipe','ignore']}).trim()
 if(head!==env.GITHUB_SHA)throw Error('Checked-out publication source differs from the selected revision')
 return {target,event}
}
try{
 const {target,event}=mainConfig()
 const privateDir=join(env.RUNNER_TEMP,'sluicework-publication');mkdirSync(privateDir,{recursive:true,mode:0o700})
 if(mode==='authorize'){
  const manifest=JSON.parse(readFileSync('.github/sluicework.json','utf8'))
  await waitForScheduledAdmission({api:githubAPI({token:env.GH_TOKEN,repository:env.GITHUB_REPOSITORY}),manifest,env,intentId:event.inputs?.sluicework_publication_request,target:target.target,kind:'manifest'})
 }else if(mode==='manifest'){
  const configFiles=JSON.parse(env.HUGO_CONFIG_FILES||'["hugo.toml"]')
  const value=generateHugoManifest({target,sourceSha:env.GITHUB_SHA,configFiles,tzdataVersion:env.HUGO_TZDATA_VERSION})
  writeFileSync(join(privateDir,'publication-manifest.json'),JSON.stringify(value)+'\n',{mode:0o600})
 }else if(mode==='render'){
  const configFiles=JSON.parse(env.HUGO_CONFIG_FILES||'["hugo.toml"]')
  const renderedAt=new Date().toISOString(),siteRoot=resolve(env.PUBLICATION_SITE_ROOT||join(privateDir,'site'))
  mkdirSync(siteRoot,{recursive:true});if(readdirSync(siteRoot).length)throw Error('Fresh publication render requires an empty site directory')
  // Regenerate metadata with the same immutable source and reviewed Hugo rules.
  const m=generateHugoManifest({target,sourceSha:env.GITHUB_SHA,configFiles,tzdataVersion:env.HUGO_TZDATA_VERSION,now:renderedAt})
  try{execFileSync('hugo',['--environment','production','--config',configFiles.join(','),'--destination',siteRoot,'--clock',renderedAt],{stdio:['ignore','ignore','ignore'],timeout:30*60*1000})}catch(e){throw Error(`Fresh Hugo publication render failed (exit ${Number.isInteger(e.status)?e.status:'unknown'})`)}
  const inventory=buildPublicationInventory(m,{sourceSha:env.GITHUB_SHA,renderedAt})
  const verified=verifyRenderedInventory(inventory,siteRoot)
  const inventoryFile=resolve(siteRoot,'.'+target.inventoryPath)
  if(!inventoryFile.startsWith(siteRoot+'/'))throw Error('Inventory path escapes site output')
  mkdirSync(join(inventoryFile,'..'),{recursive:true});writeFileSync(inventoryFile,verified.bytes)
  const bundle={version:1,sourceSha:env.GITHUB_SHA,workflowSha:env.GITHUB_SHA,renderedAt,inventoryDigest:verified.digest}
  writeFileSync(join(privateDir,'publication-build.json'),JSON.stringify(bundle)+'\n',{mode:0o600})
 }else throw Error('Unknown conditional publication command')
}catch(error){console.error(error.message);process.exitCode=1}
