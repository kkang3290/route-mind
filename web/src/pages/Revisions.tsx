import { useMemo, useState, type FormEvent } from 'react'
import { api, dateTime, type DTO } from '../api/client'
import { ConfirmButton } from '../Confirm'
import { DataTable, ErrorNotice, Loading, Modal, PageHeader, Pagination, Panel, Status } from '../components'
import { useAction, useList, useResource } from '../hooks'
import { Instances } from './Connections'

export function Revisions() {
 const revisions = useList<DTO<'Revision'>>('config-revisions')
 const state = useResource<DTO<'State'>>('state')
 const action = useAction()
 const [selected, setSelected] = useState<number | null>(null)
 async function create() {
  const result = await action.run(async () => {
   const current = await api.data<DTO<'Revision'>>(`config-revisions/${state.data!.desired_revision}`)
   return api.data<DTO<'Revision'>>('config-revisions', {method:'POST', body:{document:current.document,source_revision:current.id}})
  })
  if (result) setSelected(result.id)
 }
 return <>
  <PageHeader title="配置发布" description="不可变路由快照：创建草稿 → 验证 → 确认发布。回滚创建新版本，不改写历史。">
   <button className="primary" disabled={!state.data || action.pending} onClick={()=>void create()}>从当前版本创建草稿</button>
  </PageHeader>
  <div className="notice"><strong>已保存 ≠ 已发布 ≠ 所有实例已应用</strong><p>新请求读取权威发布指针并固定版本。实例无法加载当前版本时拒绝新请求；旧的在途请求仍可完成。权限撤销与预算调整不等待此发布。</p></div>
  <ErrorNotice error={state.error ?? revisions.error ?? action.error}/>
  {state.data && <Panel title="发布指针" aside={<Status value={state.data.draining?'running':'published'}/>}><div className="panel-body">期望配置 #{state.data.desired_revision} · 状态 CAS v{state.data.revision} · {state.data.draining?'已停止新准入':'允许新准入'}<div className="form-actions"><ConfirmButton label={state.data.draining?'恢复准入':'排空准入'} title="变更准入状态" detail="排空会拒绝新的推理请求，但不会停止已授权的在途调用。底层资源升级仍需操作员验证旧实例已全部停止。" onConfirm={async()=>{await api.data('state/drain',{method:'PUT',body:{expected_revision:state.data!.revision,draining:!state.data!.draining}})}}/></div></div></Panel>}
  <Panel title="配置修订">{revisions.isPending?<Loading/>:<DataTable rows={revisions.data?.data??[]} rowKey={r=>r.id} columns={[
   {label:'版本',cell:r=><code>#{r.id} / CAS v{r.version}</code>},
   {label:'状态',cell:r=><Status value={r.state}/>},
   {label:'来源',cell:r=>r.source_revision?`#${r.source_revision}`:'初始导入'},
   {label:'创建 / 发布',cell:r=><>{dateTime(r.created_at)}<span className="sub">{r.published_at?dateTime(r.published_at):'尚未发布'}</span></>},
   {label:'操作',cell:r=><button onClick={()=>setSelected(r.id)}>查看 #{r.id}</button>},
  ]}/>}<Pagination cursor={revisions.cursor} nextCursor={revisions.data?.next_cursor} pending={revisions.isFetching} next={revisions.next} first={revisions.first}/></Panel>
  <Instances desired={state.data?.desired_revision}/>
  {selected!==null && <RevisionDetail id={selected} state={state.data} onClose={()=>setSelected(null)}/>}
 </>
}
function RevisionDetail({id,state,onClose}:{id:number;state?:DTO<'State'>;onClose:()=>void}) {
 const query = useResource<DTO<'Revision'>>(`config-revisions/${id}`)
 return <Modal title={`配置 #${id}`} onClose={onClose}><ErrorNotice error={query.error}/>{query.isPending?<Loading/>:query.data&&<RevisionEditor key={`${id}:${query.data.version}`} revision={query.data} state={state}/>}<div className="form-actions"><button onClick={onClose}>关闭</button></div></Modal>
}
function RevisionEditor({revision,state}:{revision:DTO<'Revision'>;state?:DTO<'State'>}) {
 const baseline = useMemo(()=>JSON.stringify(revision.document,null,2),[revision.document])
 const [text,setText] = useState(baseline)
 const [validation,setValidation] = useState<{valid:boolean;warnings:string[]}|null>(null)
 const [error,setError] = useState<Error|null>(null)
 const action = useAction()
 const changed = text !== baseline
 async function save(e:FormEvent) {
  e.preventDefault();setError(null)
  let document:unknown
  try { document=JSON.parse(text) } catch { setError(new Error('请输入有效的配置 JSON'));return }
  await action.run(()=>api.data(`config-revisions/${revision.id}`,{method:'PUT',body:{version:revision.version,document}}))
  setValidation(null)
 }
 async function validate() {
  const result = await action.run(()=>api.data<{valid:boolean;warnings:string[]}>(`config-revisions/${revision.id}/validation`,{method:'POST',body:{}}))
  if(result)setValidation(result)
 }
 return <>
  <p><Status value={revision.state}/> CAS v{revision.version} · 仅能引用操作员注册的连接与额度资源。</p>
  <form onSubmit={e=>void save(e)}><label>完整配置快照（JSON）<textarea className="editor" rows={18} maxLength={550000} value={text} readOnly={revision.state!=='draft'} onChange={e=>{setText(e.target.value);setValidation(null)}} spellCheck={false}/></label><ErrorNotice error={error??action.error}/>{revision.state==='draft'&&<div className="form-actions"><button type="submit" disabled={action.pending||!changed}>保存草稿</button><button type="button" disabled={action.pending||changed} onClick={()=>void validate()}>验证草稿</button></div>}</form>
  {validation&&<div className="notice" role="status"><strong>{validation.valid?'验证通过':'验证未通过'}</strong>{validation.warnings.map(w=><p key={w}>{w}</p>)}</div>}
  {state&&<div className="form-actions">{revision.state==='draft'&&validation?.valid&&!changed&&<ConfirmButton label="发布版本" title={`发布配置 #${revision.id}`} detail={`将使用草稿 CAS v${revision.version} 和状态 CAS v${state.revision} 发布。发布不代表所有实例已应用，请检查实例心跳。`} onConfirm={async()=>{await api.data(`config-revisions/${revision.id}/publication`,{method:'POST',body:{version:revision.version,expected_revision:state.revision}})}}/>}{revision.state==='published'&&<ConfirmButton label="回滚到此版本" title="创建回滚修订" detail="创建并发布一个内容相同的新修订，不会恢复已撤销 Key、旧权限或预算余额。" danger onConfirm={async()=>{await api.data(`config-revisions/${revision.id}/rollback`,{method:'POST',body:{expected_revision:state.revision}})}}/>}</div>}
 </>
}
