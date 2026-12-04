import test from 'node:test'
import assert from 'node:assert/strict'
import {execFileSync} from 'node:child_process'
import {mkdtempSync,mkdirSync,writeFileSync,rmSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {generateHugoManifest,validatePublicationManifest,buildPublicationInventory,verifyRenderedInventory} from './hugo-publication.mjs'
const sourceSha='a'.repeat(40)
const target={target:'site',repository:'example-org/site',repositoryId:100001,ref:'main',origin:'https://example.test',timezone:'Etc/UTC',stableIdParam:'publicationId',sections:['blog'],hugoVersion:'0.170.1',timezoneDataVersion:'utc'}
function fixture(){const cwd=mkdtempSync(join(tmpdir(),'publication-hugo-test-'));mkdirSync(join(cwd,'content/blog'),{recursive:true});mkdirSync(join(cwd,'layouts'),{recursive:true});writeFileSync(join(cwd,'hugo.toml'),'baseURL="https://example.test/"\ntimeZone="Etc/UTC"\n[frontmatter]\npublishDate=["release","publishdate","date"]\n');writeFileSync(join(cwd,'layouts/single.html'),'{{ errorf "Content rendering must not run in metadata mode" }}');writeFileSync(join(cwd,'layouts/home.html'),'{{ errorf "Site rendering must not run in metadata mode" }}');return cwd}
function page(cwd,path,text){const full=join(cwd,'content',path);mkdirSync(join(full,'..'),{recursive:true});writeFileSync(full,text)}
let actual
try{actual=/\bhugo v([^+\s]+)/.exec(execFileSync('hugo',['version'],{encoding:'utf8',stdio:['ignore','pipe','pipe']}))?.[1]}catch{}
if(process.env.SLUICEWORK_REQUIRE_HUGO==='1'&&actual!=='0.170.1')throw Error('The pinned Hugo CLI is required for CI publication fixtures')
test('pinned Hugo extracts full desired state without content rendering or production flags', {skip:!actual},()=>{
  const cwd=fixture()
  try{
    mkdirSync(join(cwd,'layouts/shortcodes'),{recursive:true});writeFileSync(join(cwd,'layouts/shortcodes/probe.html'),'{{ errorf "Shortcode rendering must not run in metadata mode" }}')
    page(cwd,'blog/past.md','---\ntitle: Past\nrelease: 2030-01-01\nparams:\n  publicationId: stable-past\n---\n{{< probe >}}')
    page(cwd,'blog/future.md','---\ntitle: Future\nrelease: 2030-06-10\nexpiryDate: 2030-06-11\nparams:\n  publicationId: stable-future\n---\nFuture')
    page(cwd,'blog/unlisted.md','---\ntitle: Unlisted but renderable\nrelease: 2030-06-10\nbuild:\n  list: never\n  render: always\nparams:\n  publicationId: stable-unlisted\n---\nUnlisted')
    page(cwd,'blog/draft.md','---\ntitle: Draft\nrelease: 2030-06-10\ndraft: true\n---\nDraft')
    page(cwd,'blog/hidden/index.md','---\ntitle: Headless\nheadless: true\n---\nHeadless')
    const m=generateHugoManifest({cwd,target:{...target,hugoVersion:actual},sourceSha,configFiles:['hugo.toml'],tzdataVersion:'utc',now:'2030-06-07T12:00:00Z'})
    assert.equal(m.complete,true);assert.equal(m.entryCount,3)
    assert.deepEqual(m.entries.map(e=>e.contentId).sort(),['stable-future','stable-past','stable-unlisted'])
    assert.equal(m.entries.find(e=>e.contentId==='stable-future').publishAt,'2030-06-10T00:00:00Z')
    assert.equal(m.entries.find(e=>e.contentId==='stable-future').expiresAt,'2030-06-11T00:00:00Z')
    const inv=buildPublicationInventory(m,{sourceSha,renderedAt:'2030-06-10T00:01:00Z'})
    assert.equal(inv.entries.length,3)
    const expired=buildPublicationInventory(m,{sourceSha,renderedAt:'2030-06-12T00:01:00Z'})
    assert.equal(expired.entries.length,2)
    assert.throws(()=>verifyRenderedInventory(inv,join(cwd,'missing-site')))
  }finally{rmSync(cwd,{recursive:true,force:true})}
})
test('missing IDs, required dates, duplicate identities and mismatched pins fail visibly',{skip:!actual},()=>{
  const cwd=fixture();const t={...target,hugoVersion:actual}
  try{
    page(cwd,'blog/post.md','---\ntitle: Post\nrelease: 2030-06-10\n---\nPost')
    assert.throws(()=>generateHugoManifest({cwd,target:t,sourceSha,configFiles:['hugo.toml'],tzdataVersion:'utc'}))
    page(cwd,'blog/post.md','---\ntitle: Post\nparams:\n  publicationId: stable\n---\nPost')
    assert.throws(()=>generateHugoManifest({cwd,target:t,sourceSha,configFiles:['hugo.toml'],tzdataVersion:'utc'}))
    assert.throws(()=>generateHugoManifest({cwd,target:t,sourceSha,configFiles:['hugo.toml'],tzdataVersion:'different'}),/timezone-data/)
    assert.throws(()=>generateHugoManifest({cwd,target:{...t,hugoVersion:'0.0.0'},sourceSha,configFiles:['hugo.toml'],tzdataVersion:'utc'}),/pin/)
  }finally{rmSync(cwd,{recursive:true,force:true})}
})
test('repository-neutral manifest checks reject incomplete, duplicate and unsafe paths',()=>{
 const m={schemaVersion:1,complete:true,entryCount:1,repository:target.repository,repositoryId:target.repositoryId,target:target.target,ref:target.ref,timezone:target.timezone,sourceSha,entries:[{contentId:'stable',language:'en',publishAt:'2030-06-10T00:00:00Z',canonicalPath:'/blog/post/'}]}
 validatePublicationManifest(m,target)
 for(const path of ['https://example.test/','//example.test/','/a/../b','/%2e%2e/b','/a?x=1'])assert.throws(()=>validatePublicationManifest({...m,entries:[{...m.entries[0],canonicalPath:path}]},target))
 assert.throws(()=>validatePublicationManifest({...m,complete:false},target))
 assert.throws(()=>validatePublicationManifest({...m,entryCount:2,entries:[m.entries[0],m.entries[0]]},target))
})

test('Hugo preserves language identities, inherited drafts and zone-aware date semantics',{skip:!actual},()=>{
 const cwd=fixture()
 try{
  writeFileSync(join(cwd,'hugo.toml'),'baseURL="https://example.test/"\ntimeZone="America/New_York"\n[frontmatter]\npublishDate=["release","publishdate","date"]\n[languages.en]\nweight=1\n[languages.fr]\nweight=2\n')
  page(cwd,'blog/translated.en.md','---\ntitle: English\nrelease: 2030-03-10T02:30:00-05:00\nparams:\n  publicationId: stable-translation\n---\nEnglish')
  page(cwd,'blog/translated.fr.md','---\ntitle: French\nrelease: 2030-11-03T00:00:00\nparams:\n  publicationId: stable-translation\n---\nFrench')
  page(cwd,'blog/private/_index.md','---\ntitle: Private\ncascade:\n  draft: true\n---\n')
  page(cwd,'blog/private/post.md','---\ntitle: Inherited draft without required ID or date\n---\nHidden')
  const m=generateHugoManifest({cwd,target:{...target,hugoVersion:actual,timezone:'America/New_York',timezoneDataVersion:'reviewed-test'},sourceSha,configFiles:['hugo.toml'],tzdataVersion:'reviewed-test',now:'2030-06-07T12:00:00Z'})
  assert.equal(m.entries.length,2)
  assert.deepEqual(m.entries.map(e=>e.language).sort(),['en','fr'])
  assert.equal(m.entries.find(e=>e.language==='en').publishAt,'2030-03-10T07:30:00Z')
  assert.equal(m.entries.find(e=>e.language==='fr').publishAt,'2030-11-03T04:00:00Z')
  assert.ok(m.generator.timezoneProbes.some(p=>p.at==='2030-03-10T07:30:00Z'&&p.offset==='-04:00'))
 }finally{rmSync(cwd,{recursive:true,force:true})}
})

test('Hugo metadata retains theme configuration and mounts, explicit HTML outputs and render exclusions',{skip:!actual},()=>{
 const cwd=fixture()
 try{
  mkdirSync(join(cwd,'themes/example/layouts/custom'),{recursive:true})
  mkdirSync(join(cwd,'themes/example/content/blog'),{recursive:true})
  mkdirSync(join(cwd,'themes/example/static'),{recursive:true})
  writeFileSync(join(cwd,'themes/example/config.toml'),'[frontmatter]\npublishDate=["release"]\n')
  writeFileSync(join(cwd,'themes/example/layouts/custom/special.html'),'{{ errorf "Theme content rendering must not run" }}')
  writeFileSync(join(cwd,'themes/example/static/not-metadata.html'),'Static copying must not run')
  writeFileSync(join(cwd,'themes/example/content/blog/from-theme.md'),'---\ntitle: Theme content\nrelease: 2030-06-10\nparams:\n  publicationId: stable-theme\n---\nTheme content')
  writeFileSync(join(cwd,'hugo.toml'),'baseURL="https://example.test/"\ntimeZone="Etc/UTC"\ntheme="example"\n[frontmatter]\npublishDate=["release"]\n')
  page(cwd,'blog/explicit.md','---\ntitle: Explicit HTML\nrelease: 2030-06-10\nlayout: special\ntype: custom\noutputs: [HTML]\nparams:\n  publicationId: stable-explicit\n---\nText')
  page(cwd,'blog/non-html.md','---\ntitle: No HTML\nrelease: 2030-06-10\noutputs: [JSON]\n---\nText')
  page(cwd,'blog/non-rendered.md','---\ntitle: No rendering\nrelease: 2030-06-10\nbuild:\n  list: always\n  render: never\n---\nText')
  const m=generateHugoManifest({cwd,target:{...target,hugoVersion:actual},sourceSha,configFiles:['hugo.toml'],tzdataVersion:'utc',now:'2030-06-07T12:00:00Z'})
  assert.deepEqual(m.entries.map(e=>e.contentId).sort(),['stable-explicit','stable-theme'])
 }finally{rmSync(cwd,{recursive:true,force:true})}
})
