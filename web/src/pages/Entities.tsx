import { useState, type FormEvent } from 'react'
import { api, dateTime, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, Modal, PageHeader, Pagination, Panel, Status } from '../components'
import { useAction, useList } from '../hooks'
const names={tenants:'租户',projects:'项目',principals:'主体'} as const
type Kind=keyof typeof names
export const permissionText=(v:string[]|null)=>v===null?'':v.length?v.join(', '):'-'
export const parsePermissions=(s:string):string[]|null=>s.trim()===''?null:s.trim()==='-'?[]:s.split(',').map(s=>s.trim()).filter(Boolean)
export function Entities({kind}:{kind:Kind}){
 const query=useList<DTO<'Entity'>>(kind),[editing,setEditing]=useState<DTO<'Entity'>|null|undefined>(undefined)
 return <><PageHeader title={`${names[kind]}管理`} description="独立身份与实时权限；禁用和策略调整对后续准入生效，不依赖配置发布。"><button className="primary" onClick={()=>setEditing(null)}>创建{names[kind]}</button></PageHeader><ErrorNotice error={query.error}/><Panel title={`${names[kind]}列表`}>{query.isPending?<Loading/>:<DataTable rows={query.data?.data??[]} rowKey={r=>r.id} columns={[{label:'名称 / ID',cell:r=><><strong>{r.name}</strong><code className="sub">{r.id}</code></>},{label:'上级',cell:r=>r.parent_id??'—'},{label:'状态',cell:r=><Status value={r.enabled?'enabled':'disabled'}/>},{label:'模型权限',cell:r=>r.models===null?'继承上级':r.models.length?r.models.join(', '):'全部拒绝'},{label:'修订 / 创建时间',cell:r=><>v{r.revision}<span className="sub">{dateTime(r.created_at)}</span></>},{label:'操作',cell:r=><button onClick={()=>setEditing(r)}>编辑</button>} ]}/>}<Pagination cursor={query.cursor} nextCursor={query.data?.next_cursor} pending={query.isFetching} next={query.next} first={query.first}/></Panel>{editing!==undefined&&<EntityForm kind={kind} entity={editing} onClose={()=>setEditing(undefined)}/>}</>
}
function EntityForm({kind,entity,onClose}:{kind:Kind;entity:DTO<'Entity'>|null;onClose:()=>void}){
 const action=useAction(),[enabled,setEnabled]=useState(entity?.enabled??true)
 async function submit(e:FormEvent<HTMLFormElement>){e.preventDefault();const f=new FormData(e.currentTarget)
  const input:DTO<'EntityInput'>={name:String(f.get('name')),models:parsePermissions(String(f.get('models')??'')),providers:parsePermissions(String(f.get('providers')??'')),policy:entity?.policy??{},enabled}
  if(entity){input.revision=entity.revision}else if(f.get('id'))input.id=String(f.get('id'))
  if(kind!=='tenants')input.parent_id=String(f.get('parent'))
  if(kind==='principals'){input.allow_agent=f.get('agent')==='on';input.server_tools=String(f.get('tools')??'').split(',').map(s=>s.trim()).filter(Boolean)}
  const result=await action.run(()=>api.data<DTO<'Entity'>>(`${kind}${entity?`/${encodeURIComponent(entity.id)}`:''}`,{method:entity?'PUT':'POST',body:input}));if(result)onClose()
 }
 return <Modal title={`${entity?'编辑':'创建'}${names[kind]}`} onClose={()=>{if(!action.pending)onClose()}}><form onSubmit={e=>void submit(e)}><div className="form-grid"><label>{names[kind]} ID<input name="id" defaultValue={entity?.id} disabled={!!entity} placeholder="留空自动生成" maxLength={128}/></label><label>名称<input name="name" defaultValue={entity?.name} required maxLength={200}/></label>{kind!=='tenants'&&<label className="full">{kind==='projects'?'租户 ID':'项目 ID'}<input name="parent" defaultValue={entity?.parent_id} readOnly={!!entity} required maxLength={128}/></label>}<label>允许模型<input name="models" defaultValue={permissionText(entity?.models??null)} placeholder="留空继承上级" maxLength={8192}/></label><label>允许 Provider<input name="providers" defaultValue={permissionText(entity?.providers??null)} placeholder="留空继承上级" maxLength={8192}/></label><div className="help full">权限列表以逗号分隔；留空表示继承，单独输入 - 表示全部拒绝。最终权限始终取所有上级的交集。</div>{kind==='principals'&&<><label className="check"><input name="agent" type="checkbox" defaultChecked={entity?.allow_agent}/>允许 Agent 执行</label><label>允许服务端工具<input name="tools" defaultValue={entity?.server_tools?.join(', ')} placeholder="逗号分隔；留空禁用"/></label></>}<label className="check full"><input type="checkbox" checked={enabled} onChange={e=>setEnabled(e.target.checked)}/>启用{names[kind]}</label>{entity?.enabled&&!enabled&&<label className="check full"><input type="checkbox" required/>确认禁用：此身份下的后续请求将被拒绝；已发出的调用无法撤回。</label>}</div><ErrorNotice error={action.error}/><div className="form-actions"><button type="button" disabled={action.pending} onClick={onClose}>取消</button><button type="submit" className="primary" disabled={action.pending}>{action.pending?'正在保存…':`保存${names[kind]}`}</button></div></form></Modal>
}
