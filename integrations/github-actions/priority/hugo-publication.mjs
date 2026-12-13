// Hugo resolves front matter, dates, cascades, languages and build eligibility.
// Only our small metadata templates are rendered; repository content templates
// and image pipelines are not invoked. The production render keeps its own flags.
import {execFileSync} from 'node:child_process'
import {mkdtempSync,mkdirSync,writeFileSync,readFileSync,readdirSync,rmSync,realpathSync,lstatSync,existsSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {join,resolve,isAbsolute} from 'node:path'
import {fileURLToPath} from 'node:url'
import {hash} from './conditional.mjs'
const pattern=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/
const ensure=(v,m)=>{if(!v)throw Error(m)}
const stamp=date=>new Date(date).toISOString()
// Official release builds append a Git commit hash before feature metadata;
// Homebrew may emit only +extended/+withdeploy. Neither changes the release pin.
// Prerelease/development suffixes are deliberately not normalized into a release.
export function hugoReleaseVersion(output){
  const match=/^hugo v(\d+\.\d+\.\d+)(?:-([a-f0-9]{7,64}))?(?:\+[^\s]+)?(?:\s|$)/i.exec(String(output).trim())
  ensure(match,'Unrecognized Hugo release version')
  return match[1]
}
export function validatePublicationManifest(m,target){
  ensure(m?.schemaVersion===1&&m.complete===true&&Array.isArray(m.entries)&&m.entryCount===m.entries.length&&m.entries.length<=10000,'Incomplete or oversized publication manifest')
  ensure(m.target===target.target&&m.ref===target.ref&&m.timezone===target.timezone&&m.repository===target.repository&&m.repositoryId===target.repositoryId&&/^[a-f0-9]{40}$/.test(m.sourceSha),'Publication manifest identity differs')
  const seen=new Set()
  for(const e of m.entries){
    ensure(pattern.test(e.contentId)&&pattern.test(e.language)&&Number.isFinite(Date.parse(e.publishAt)),'Missing stable content ID, language or resolved publication date')
    const key=`${e.contentId}\0${e.language}`;ensure(!seen.has(key),'Duplicate stable content/language identity');seen.add(key)
    ensure(typeof e.canonicalPath==='string'&&e.canonicalPath.startsWith('/')&&!e.canonicalPath.startsWith('//')&&!/[\\?#\x00\r\n]/.test(e.canonicalPath),'Invalid canonical path')
    const decoded=decodeURIComponent(e.canonicalPath);ensure(!/[\\?#\x00\r\n]/.test(decoded)&&!decoded.startsWith('//')&&!decoded.split('/').some(x=>x==='.'||x==='..'),'Invalid canonical path')
    if(e.expiresAt)ensure(Date.parse(e.expiresAt)>Date.parse(e.publishAt),'Invalid content expiry')
  }
  ensure(Buffer.byteLength(JSON.stringify(m))<=2*1024*1024,'Publication manifest exceeds two MiB')
  return m
}
// `hugo config mounts` emits consecutive JSON documents, one per resolved
// module. These are Hugo's effective mounts, not a second content parser.
function mountDocuments(raw){
  const values=[];let start=-1,depth=0,string=false,escape=false
  for(let i=0;i<raw.length;i++){
    const c=raw[i]
    if(start<0){if(/\s/.test(c))continue;ensure(c==='{','Invalid Hugo mount metadata');start=i}
    if(string){if(escape)escape=false;else if(c==='\\')escape=true;else if(c==='"')string=false}
    else if(c==='"')string=true
    else if(c==='{')depth++
    else if(c==='}'&&--depth===0){values.push(JSON.parse(raw.slice(start,i+1)));start=-1}
  }
  ensure(start<0&&values.length>0&&values.length<=128,'Incomplete or oversized Hugo mount metadata')
  return values
}
export function generateHugoManifest({cwd=process.cwd(),hugo='hugo',target,sourceSha,configFiles,environment='production',tzdataVersion,now=new Date()}){
  ensure(Array.isArray(configFiles)&&configFiles.length>0&&configFiles.every(v=>typeof v==='string'&&v&&!v.includes(',')),'Supply the repository’s exact Hugo configuration files')
  ensure(pattern.test(target.stableIdParam)&&Array.isArray(target.sections)&&target.sections.every(s=>pattern.test(s)),'Configure stableIdParam and managed sections')
  ensure(target.hugoVersion&&target.timezoneDataVersion&&tzdataVersion===target.timezoneDataVersion,'Hugo timezone-data version differs from the reviewed policy')
  const run=args=>{try{return execFileSync(hugo,args,{cwd,encoding:'utf8',maxBuffer:3*1024*1024,timeout:120000,stdio:['ignore','pipe','pipe']})}catch(error){const status=Number.isInteger(error.status)?error.status:'unknown';throw Error(`Hugo metadata extraction failed (exit ${status}); check the reviewed date, stable-ID and build configuration`)}}
  const version=hugoReleaseVersion(run(['version']))
  ensure(version===target.hugoVersion,'Hugo executable differs from the repository pin')
  const args=['--environment',environment,'--config',configFiles.join(',')]
  const config=JSON.parse(run(['config',...args,'--format','json']))
  ensure(config.timezone===target.timezone,'Effective Hugo timeZone differs from the publication target')
  ensure(config.buildfuture!==true&&config.builddrafts!==true&&config.buildexpired!==true,'Production Hugo configuration must exclude future, draft and expired content')
  ensure(Object.values(config.languages||{}).every(language=>language.buildfuture!==true&&language.builddrafts!==true&&language.buildexpired!==true&&(!language.timezone||language.timezone===target.timezone)),'Language-specific Hugo eligibility or timezone differs from the publication contract')
  const scratch=mkdtempSync(join(tmpdir(),'sluicework-hugo-metadata-'))
  try{
    const layouts=join(scratch,'layouts'),destination=join(scratch,'metadata'),empty=join(scratch,'empty');mkdirSync(layouts);mkdirSync(destination);mkdirSync(empty)
    const template=readFileSync(fileURLToPath(new URL('./hugo-publication.gotmpl',import.meta.url)),'utf8')
    // Render one metadata document per HTML page. Unlike RegularPages, this
    // includes renderable pages whose effective build.list is "never"; Hugo
    // still excludes headless/render-never pages, drafts and non-HTML outputs.
    for(const name of ['home.sluicework.json','index.sluicework.json','page.html','single.html','_default/single.html','section.html','list.html','_default/list.html']){
      const file=join(layouts,name);mkdirSync(join(file,'..'),{recursive:true});writeFileSync(file,template)
    }
    const params={...target,originPrefix:target.origin.replace(/\/$/,'')+'/',sourceSha,generatedAt:stamp(now),hugoVersion:version,tzdataVersion,probeInstants:[stamp(now),stamp(new Date(Date.parse(now)+183*86400000))]}
    const overlay=join(scratch,'metadata.json')
    const mounts=[]
    for(const module of mountDocuments(run(['config','mounts',...args]))){
      ensure(typeof module.dir==='string'&&isAbsolute(module.dir)&&Array.isArray(module.mounts),'Invalid Hugo module mount metadata')
      for(const mount of module.mounts){
        ensure(typeof mount.source==='string'&&typeof mount.target==='string','Invalid Hugo mount')
        if(/^(content|data|i18n|assets)(\/|$)/.test(mount.target))mounts.push({...mount,source:resolve(module.dir,mount.source)})
        if(mount.target==='layouts'){
          for(const dir of ['shortcodes','_shortcodes']){
            const source=resolve(module.dir,mount.source,dir)
            function copyShortcodes(path,relative=''){
              for(const file of readdirSync(path,{withFileTypes:true})){
                const rel=join(relative,file.name),full=join(path,file.name)
                if(file.isDirectory())copyShortcodes(full,rel)
                else if(file.isFile()){
                  const output=join(layouts,dir,rel);mkdirSync(join(output,'..'),{recursive:true})
                  // Hugo checks shortcode names and paired grammar during
                  // parsing. Retain their definitions without ever calling
                  // Content or executing the shortcode templates.
                  if(!existsSync(output))writeFileSync(output,readFileSync(full))
                }
              }
            }
            if(existsSync(source))copyShortcodes(source)
          }
        }
      }
    }
    mounts.push({source:layouts,target:'layouts'},{source:empty,target:'static'},{source:empty,target:'archetypes'})
    // Materialize Hugo's effective production configuration. Flattening its
    // already-resolved mounts excludes all repository/theme layouts and static
    // copying, while retaining content mounts, languages, cascades and dates.
    // Only shortcode definitions remain for grammar checks; the metadata
    // templates never execute them or render bodies, JS or images.
    const languages=Object.fromEntries(Object.entries(config.languages||{}).map(([key,value])=>[key,{...value,buildfuture:true,buildexpired:true,builddrafts:false}]))
    const metadataConfig={...config,buildfuture:true,buildexpired:true,builddrafts:false,...(Object.keys(languages).length?{languages}:{}),theme:[],module:{...config.module,imports:[],mounts},params:{...config.params,sluiceworkPublication:params},outputformats:{...config.outputformats,sluicework:{mediaType:'application/json',baseName:'publication-manifest',isPlainText:true,notAlternative:true}},outputs:{...config.outputs,home:['Sluicework']},segments:{sluiceworkmetadata:{includes:[{kind:'{home,page,section}',output:'{sluicework,html}'}]}},disablealiases:true,disablesitemap:true,disablerss:true,build:{...config.build,writeStats:false}}
    writeFileSync(overlay,JSON.stringify(metadataConfig))
    run(['--environment',environment,'--config',overlay,'--configDir',empty,'--destination',destination,'--buildFuture','--buildExpired','--renderSegments','sluiceworkmetadata','--clock',stamp(now),'--noBuildLock'])
    const files=[];function walk(dir){for(const f of readdirSync(dir,{withFileTypes:true})){const p=join(dir,f.name);if(f.isDirectory())walk(p);else {ensure(f.isFile()&&lstatSync(p).size<=2*1024*1024,'Invalid or oversized Hugo metadata output');files.push(p);ensure(files.length<=10128,'Too many Hugo metadata documents')}}}walk(destination)
    ensure(files.length>0,'Hugo did not emit the metadata-only output')
    const values=files.map(f=>JSON.parse(readFileSync(f,'utf8')))
    const m={...values[0],entries:[],entryCount:0,generator:{...values[0].generator,timezoneProbes:[]}}
    const probes=new Map()
    for(const value of values){
      const header=v=>({...v,entries:[],entryCount:0,generator:{...v.generator,timezoneProbes:[]}})
      ensure(JSON.stringify(header(value))===JSON.stringify(header(m)),'Language outputs disagree about publication desired state')
      m.entries.push(...value.entries)
      for(const probe of value.generator.timezoneProbes)probes.set(probe.at,probe)
    }
    m.entryCount=m.entries.length;m.generator.timezoneProbes=[...probes.values()]
    validatePublicationManifest(m,target)
    return m
  }finally{rmSync(scratch,{recursive:true,force:true})}
}
export function buildPublicationInventory(manifest,{sourceSha,renderedAt}){
  ensure(manifest.sourceSha===sourceSha&&Number.isFinite(Date.parse(renderedAt)),'Invalid authoritative render clock')
  const at=Date.parse(renderedAt)
  return {schemaVersion:1,repositoryId:manifest.repositoryId,target:manifest.target,sourceSha,renderedAt:stamp(renderedAt),entries:manifest.entries.filter(e=>Date.parse(e.publishAt)<=at&&(!e.expiresAt||at<Date.parse(e.expiresAt)))}
}
// Call after a normal fresh render using the same --clock value. Require each
// claimed page to exist in the actual bundle; the repository verifies its full
// bundle separately before publication and uploads this inventory with it.
export function verifyRenderedInventory(inventory,siteRoot){
  for(const e of inventory.entries){const urlPath=decodeURIComponent(e.canonicalPath);ensure(!urlPath.split('/').some(p=>p==='..'||p==='.'),'Unsafe inventory path');const file=resolve(siteRoot,'.'+urlPath+(urlPath.endsWith('/')?'index.html':''));const root=realpathSync(siteRoot);ensure(file.startsWith(resolve(siteRoot)+'/')&&realpathSync(file).startsWith(root+'/')&&lstatSync(file).isFile()&&!lstatSync(file).isSymbolicLink(),'Inventory path escapes site output or is not a regular page');readFileSync(file)}
  const raw=Buffer.from(JSON.stringify(inventory)+'\n')
  return {bytes:raw,digest:hash(raw)}
}
