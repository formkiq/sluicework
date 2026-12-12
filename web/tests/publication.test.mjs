import assert from 'node:assert/strict'
import {afterEach, test} from 'node:test'
import {JSDOM} from 'jsdom'

// This DOM fixture has no resource loader or live backend. Fetch is replaced
// below and rejects every route outside the synthetic publication contract.
const dom = new JSDOM('<!doctype html><html><body></body></html>', {url:'http://localhost/'})
for (const name of ['window','document','HTMLElement','HTMLDialogElement','HTMLInputElement','FormData','Event','MouseEvent'])
  Object.defineProperty(globalThis,name,{value: name==='window'?dom.window:dom.window[name],configurable:true})
globalThis.IS_REACT_ACT_ENVIRONMENT = true
const {createElement:h,act,useState} = await import('react')
const {createRoot} = await import('react-dom/client')
const {PublicationTargets} = await import('../src/publication.tsx')
const {Dialog} = await import('../src/ui.tsx')
const {Jobs} = await import('../src/views.tsx')

// jsdom does not implement modal layout or native focus return. Deliberately
// omit that return here so the regression exercises Sluicework's own cleanup.
dom.window.HTMLDialogElement.prototype.showModal = function(){this.setAttribute('open','');this.querySelector('button')?.focus()}
dom.window.HTMLDialogElement.prototype.close = function(){this.removeAttribute('open')}
let reveals=[]
dom.window.HTMLElement.prototype.scrollIntoView = function(options){reveals.push({element:this,options})}
let root,container,calls,latest,gets,putStatus,reloadUnavailable
const target={repository:'example-org/site',repositoryId:7,target:'site',ref:'main',owner:'example',timezone:'Etc/UTC',hugoVersion:'0.170.1',timezoneDataVersion:'utc',origin:'https://example.test',inventoryPath:'/publication-inventory.json',buildWorkflow:'ci.yml',manifestWorkflow:'index.yml',automationActorId:123,enabled:true,dryRun:false}
const summary=()=>({target:{...target},revision:2,generation:1,status:'building',outstanding:1,dueCount:1,restoreRequired:false,recent:[],active:{id:'release',state:'building',attempts:[]}})
const response=(status,value)=>new Response(JSON.stringify(value),{status,headers:{'Content-Type':'application/json'}})
async function mount(component){
  reveals=[];calls=[];latest=summary();gets=0;putStatus=409;reloadUnavailable=false
  globalThis.fetch=async(url,options={})=>{
    const method=options.method||'GET'
    calls.push({url,method,body:options.body?JSON.parse(options.body):null})
    if(url==='/api/v1/publication-targets'&&method==='GET'){
      gets++
      if(gets>1&&reloadUnavailable)return response(503,{error:'Synthetic read unavailable'})
      return response(200,{configured:true,owner:'example',targets:[structuredClone(latest)]})
    }
    if(url==='/api/v1/publication-targets'&&method==='PUT')return response(putStatus,putStatus===409?{error:'Publication target changed; refresh before saving'}:{})
    if(url==='/api/v1/publication-targets/7%3Asite/rollback'&&method==='POST')return response(409,{error:'Publication target changed; refresh before saving'})
    throw new Error('Unexpected synthetic API request')
  }
  container=document.createElement('div');document.body.append(container)
  root=createRoot(container)
  await act(async()=>root.render(component))
}
afterEach(async()=>{
  if(root)await act(async()=>root.unmount())
  container?.remove();root=null
})
const button=(text,scope=document)=>[...scope.querySelectorAll('button')].find(value=>value.textContent===text)
async function click(element){assert.ok(element,'Missing button');await act(async()=>element.click())}
async function type(input,text){
  assert.ok(input,'Missing input')
  await act(async()=>{Object.getOwnPropertyDescriptor(dom.window.HTMLInputElement.prototype,'value').set.call(input,text);input.dispatchEvent(new Event('input',{bubbles:true}))})
}
async function submit(){await act(async()=>document.querySelector('dialog form').dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})))}
async function configure(){await click(button('Configure'));return document.querySelector('dialog')}

test('conflict preserves edits and reveals/focuses the alert on every failed save',async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  const dialog=await configure()
  dialog.querySelector('details').open=true
  const rollback=dialog.querySelector('input[pattern]')
  await type(rollback,'b'.repeat(40))
  await type(dialog.querySelector('[name=origin]'),'https://edited.example.test')
  for(let attempt=0;attempt<2;attempt++){
    rollback.focus();reveals=[]
    await submit()
    const alert=dialog.querySelector('[role=alert]')
    assert.match(alert.textContent,/changed; refresh/)
    assert.equal(document.activeElement,alert)
    assert.ok(reveals.some(value=>value.element===alert))
    assert.equal(rollback.value,'b'.repeat(40))
    assert.equal(dialog.querySelector('[name=origin]').value,'https://edited.example.test')
    assert.equal(dialog.querySelector('details').open,true)
  }
  assert.equal(calls.filter(value=>value.method==='PUT').length,2)
  assert.equal(calls.filter(value=>value.method==='POST').length,0)
  assert.equal(gets,1,'Conflict must not silently reload/rebase the submitted revision')
})

test('explicit reload discards edits, reads current settings and uses the new revision',async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  const dialog=await configure()
  await type(dialog.querySelector('[name=origin]'),'https://edited.example.test')
  await submit()
  latest={...summary(),revision:9,target:{...target,origin:'https://current.example.test'}}
  await click(button('Reload current target (discard edits)'))
  assert.equal(dialog.querySelector('[name=origin]').value,'https://current.example.test')
  assert.equal(document.activeElement,dialog.querySelector('[role=status]'))
  assert.equal(dialog.querySelector('[role=alert]'),null)
  assert.equal(calls.filter(value=>value.method==='PUT').length,1,'Reload must not write')
  putStatus=200
  await submit()
  const saved=calls.filter(value=>value.method==='PUT').at(-1).body
  assert.equal(saved.revision,9)
  assert.equal(saved.target.origin,'https://current.example.test')
  assert.equal(document.querySelector('dialog'),null)
})

test('failed reload retains edits and leaves the reload path available',async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  const dialog=await configure()
  await type(dialog.querySelector('[name=origin]'),'https://edited.example.test')
  await submit();reloadUnavailable=true
  await click(button('Reload current target (discard edits)'))
  assert.match(dialog.querySelector('[role=alert]').textContent,/read unavailable/)
  assert.equal(dialog.querySelector('[name=origin]').value,'https://edited.example.test')
  assert.ok(button('Reload current target (discard edits)'))
  assert.equal(document.activeElement,dialog.querySelector('[role=alert]'))
})

test('rollback conflicts reveal the same alert without clearing the entered SHA',async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  // Load a current idle target so rollback is eligible.
  latest.active=undefined
  await click(button('Configure'))
  // The first view still has the original active snapshot: reload it through
  // the supported save-conflict path rather than bypassing the UI guard.
  await submit();await click(button('Reload current target (discard edits)'))
  const dialog=document.querySelector('dialog')
  await type(dialog.querySelector('input[pattern]'),'c'.repeat(40))
  await click(button('Pause and reindex this rollback'))
  const alert=dialog.querySelector('[role=alert]')
  assert.equal(document.activeElement,alert)
  assert.equal(dialog.querySelector('input[pattern]').value,'c'.repeat(40))
  assert.equal(calls.filter(value=>value.method==='POST').length,1)
})

for(const dismissal of ['escape','header','footer'])test(`publication dialog returns focus to its invoker after ${dismissal}`,async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  const opener=button('Add publication target')
  opener.focus();await click(opener)
  const dialog=document.querySelector('dialog')
  if(dismissal==='escape')await act(async()=>dialog.dispatchEvent(new Event('cancel',{cancelable:true})))
  else if(dismissal==='header')await click(dialog.querySelector('[aria-label="Close dialog"]'))
  else await click(button('Close',dialog))
  assert.equal(document.querySelector('dialog'),null)
  assert.equal(document.activeElement,opener)
})

test('mouse-opened editor returns to Configure even when the button was not focused',async()=>{
  await mount(h(PublicationTargets,{admin:true}))
  const opener=button('Configure')
  assert.notEqual(document.activeElement,opener)
  await click(opener)
  await act(async()=>document.querySelector('dialog').dispatchEvent(new Event('cancel',{cancelable:true})))
  assert.equal(document.activeElement,opener)
})

test('shared dialog also restores focus without an explicit publication invoker',async()=>{
  function Harness(){const [open,setOpen]=useState(false);return h('div',null,h('button',{onClick:()=>setOpen(true)},'Open fixture'),open&&h(Dialog,{title:'Fixture',close:()=>setOpen(false)},h('input')))}
  await mount(h(Harness))
  const opener=button('Open fixture');opener.focus();await click(opener)
  await act(async()=>document.querySelector('dialog').dispatchEvent(new Event('cancel',{cancelable:true})))
  assert.equal(document.activeElement,opener)
})

test('selecting Publications preserves every enabled, focusable Jobs tab',async()=>{
  await mount(h(Jobs,{cluster:{jobs:[],schedules:[]},admin:true,actions:{editJob(){},schedule(){}}}))
  await click(button('Publications'))
  const tabs=[...document.querySelectorAll('.tabs button')]
  assert.equal(tabs.length,3)
  for(const tab of tabs){assert.equal(tab.disabled,false);assert.equal(tab.tabIndex,0);tab.focus();assert.equal(document.activeElement,tab)}
  assert.equal(button('Publications').className,'selected')
  assert.ok(button('Add publication target'))
})
