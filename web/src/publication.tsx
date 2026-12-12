import {useEffect,useState} from 'react'
import {api} from './api'
import {Dialog,Field,Panel,ErrorMessage,Empty} from './ui'
import {when} from './model'

type Target={repository:string;repositoryId:number;target:string;ref:string;owner:string;timezone:string;hugoVersion:string;timezoneDataVersion:string;origin:string;inventoryPath:string;buildWorkflow:string;manifestWorkflow:string;automationActorId:number;enabled:boolean;dryRun:boolean}
type Intent={id:string;runId?:number;sourceSha:string;createdAt:string}
type Summary={target:Target;revision:number;generation:number;status:string;issue?:string;sourceSha?:string;acceptedAt?:string;nextDueAt?:string;nextWakeAt?:string;outstanding:number;dueCount:number;restoreRequired:boolean;active?:{id:string;state:string;attempts:Intent[];nextAttemptAt?:string};recent:{requestId:string;state:string;at:string;attempts:number}[]}
type View={configured:boolean;owner?:string;targets:Summary[]}
const labels:Record<string,string>={paused:'Paused',preflight_wait:'Waiting for dispatch preflight',idle:'Idle',due:'Content due',dry_run:'Dry run · content due',refresh_required:'Refresh required',building:'Building',publishing:'Publishing',confirmed:'Confirmed',failed:'Failed',reconciliation_required:'Reconciliation required',retry_wait:'Waiting to retry'}
export function PublicationTargets({admin}:{admin:boolean}){
 const [view,setView]=useState<View>({configured:false,targets:[]}),[error,setError]=useState(''),[editing,setEditing]=useState<Summary|null|undefined>(),[busy,setBusy]=useState('')
 const refresh=async()=>{try{setView(await api<View>('/publication-targets'));setError('')}catch(e){setError(String(e))}}
 useEffect(()=>{void refresh();const timer=setInterval(()=>{void refresh()},30000);return()=>clearInterval(timer)},[])
 const act=async(row:Summary,operation:string)=>{setBusy(row.target.target);try{await api(`/publication-targets/${encodeURIComponent(`${row.target.repositoryId}:${row.target.target}`)}/${operation}`,'POST',{revision:row.revision,...(operation==='retry'?{sourceSha:row.active?.attempts.at(-1)?.sourceSha}:{})});await refresh()}catch(e){setError(String(e))}finally{setBusy('')}}
 return <>
  <Panel title="Conditional publications" action={admin&&view.configured?<button onClick={()=>setEditing(null)}>Add publication target</button>:undefined}>
   <p>Publish approved content when it becomes due. Empty days do not start builds. Times indicate eligibility; the site goes live after building and verified publication.</p>
   {error&&<ErrorMessage>{error}</ErrorMessage>}
   {!view.configured?<Empty title="Connect a publication schedule owner">Configure the server’s publication connection to the existing SQLite dispatcher or private DynamoDB store, then approve targets here.</Empty>:view.targets.length===0?<Empty title="No publication targets">Add a reviewed repository integration, ingest its manifest and reconcile live coverage before enabling publication.</Empty>:view.targets.map(row=>{
    const t=row.target,last=row.active?.attempts.at(-1)
    return <article className="publication-target" key={`${t.repositoryId}:${t.target}`}>
     <h3>{t.repository} · {t.target}</h3>
     <p><strong>{labels[row.status]||row.status}</strong> · {t.enabled?'Enabled':'Paused'}{t.dryRun?' · Dry run':''}</p>
     <dl className="detail-grid"><div><dt>Branch / time zone</dt><dd>{t.ref} · {t.timezone}</dd></div><div><dt>Accepted source</dt><dd>{row.sourceSha?.slice(0,12)||'Awaiting authenticated manifest'} · {when(row.acceptedAt)}</dd></div><div><dt>Next due</dt><dd>{when(row.nextDueAt,t.timezone)}</dd></div><div><dt>Outstanding entries</dt><dd>{row.outstanding}</dd></div><div><dt>Schedule owner</dt><dd>{t.owner}</dd></div></dl>
     {row.restoreRequired&&<p>Enrollment or restored state requires verified live coverage before enabling this target.</p>}
     {row.issue&&<p className="error-text">{row.issue}</p>}
     {last&&<p>Release coordinator: {t.buildWorkflow} · Attempt {row.active?.attempts.length} · {last.runId?<a href={`https://github.com/${t.repository}/actions/runs/${last.runId}`} target="_blank" rel="noreferrer">Coordinator run {last.runId}</a>:'Dispatch outcome pending reconciliation'}{row.active?.nextAttemptAt?` · Retry ${when(row.active.nextAttemptAt)}`:''}</p>}
     <div className="actions"><button disabled={!!busy||!t.enabled} onClick={()=>void act(row,'pause')}>Pause new releases</button><button disabled={!!busy} onClick={()=>void act(row,'reconcile')}>Reconcile live coverage</button>{admin&&<><button disabled={!!busy||!!row.active} onClick={()=>void act(row,'refresh')}>Refresh publication index</button>{row.active?.state==='failed'&&<button disabled={!!busy||!t.enabled||t.dryRun||row.restoreRequired} onClick={()=>void act(row,'retry')}>Retry known failure</button>}<button disabled={!!busy} onClick={()=>setEditing(row)}>Configure</button></>}</div>
     {row.recent?.length>0&&<details><summary>Recent releases</summary><ul>{row.recent.map(release=><li key={release.requestId}>{labels[release.state]||release.state} · {when(release.at)} · {release.attempts} attempts</li>)}</ul></details>}
    </article>
   })}
  </Panel>
  {editing!==undefined&&<TargetEditor owner={view.owner||''} row={editing} close={()=>setEditing(undefined)} saved={refresh}/>}
 </>
}
function TargetEditor({owner,row,close,saved}:{owner:string;row:Summary|null;close:()=>void;saved:()=>Promise<void>}){
 const [error,setError]=useState(''),[saving,setSaving]=useState(false),[rollback,setRollback]=useState(''),t=row?.target
 return <Dialog title={t?'Configure publication target':'Add publication target'} close={close}>
  <form onSubmit={async event=>{event.preventDefault();setSaving(true);const data=new FormData(event.currentTarget),get=(key:string)=>String(data.get(key)||'').trim();try{const target:Target={repository:get('repository'),repositoryId:Number(get('repositoryId')),target:get('target'),ref:get('ref'),owner,timezone:get('timezone'),hugoVersion:get('hugoVersion'),timezoneDataVersion:get('timezoneDataVersion'),origin:get('origin'),inventoryPath:get('inventoryPath'),buildWorkflow:get('buildWorkflow'),manifestWorkflow:get('manifestWorkflow'),automationActorId:Number(get('automationActorId')),enabled:data.has('enabled'),dryRun:data.has('dryRun')};await api('/publication-targets','PUT',{target,revision:row?.revision||0});await saved();close()}catch(e){setError(String(e))}finally{setSaving(false)}}}>
   <div className="form-body">
   {error&&<ErrorMessage>{error}</ErrorMessage>}
   {([['repository','Repository','example-org/site'],['repositoryId','Verified repository ID',''],['target','Publication target','site'],['ref','Protected default branch','main'],['timezone','IANA time zone','Etc/UTC'],['hugoVersion','Pinned Hugo version','0.170.1'],['timezoneDataVersion','Reviewed timezone-data version','utc'],['origin','Approved site origin','https://example.test'],['inventoryPath','Published inventory path','/publication-inventory.json'],['buildWorkflow','Approved build coordinator','main.yml'],['manifestWorkflow','Metadata-only workflow','publication-index.yml'],['automationActorId','Verified GitHub App bot user ID','']] as const).map(([key,label,fallback])=><Field key={key} label={label}><input name={key} required defaultValue={String(t?.[key]??fallback)}/></Field>)}
   <label className="check"><input type="checkbox" name="dryRun" defaultChecked={t?.dryRun??true}/>Dry run: report due content without starting release builds</label>
   <label className="check"><input type="checkbox" name="enabled" disabled={!row||row.restoreRequired} defaultChecked={t?.enabled??false}/>Enable conditional publication</label>
   <p>New targets start paused. The repository’s reviewed publication policy must match. Refresh the index and reconcile verified live coverage before enabling.</p>
   {row&&<details><summary>Deliberate branch rollback</summary><Field label="Current protected-branch commit" hint="Use only after deliberately rolling the branch back. This pauses publication and requires a new authenticated index and live reconciliation."><input value={rollback} onChange={event=>setRollback(event.target.value)} pattern="[a-f0-9]{40}"/></Field><button type="button" disabled={saving||!!row.active||!/^[a-f0-9]{40}$/.test(rollback)} onClick={async()=>{setSaving(true);try{await api(`/publication-targets/${encodeURIComponent(`${row.target.repositoryId}:${row.target.target}`)}/rollback`,'POST',{revision:row.revision,sourceSha:rollback});await saved();close()}catch(e){setError(String(e))}finally{setSaving(false)}}}>Pause and reindex this rollback</button></details>}
   </div><footer className="dialog-foot"><button type="button" disabled={saving} onClick={close}>Close</button><button className="primary" disabled={saving}>Save target</button></footer>
  </form>
 </Dialog>
}
