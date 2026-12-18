import { useState, type FormEvent } from 'react'
import { api, moneyMicros, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, Modal, PageHeader, Panel } from '../components'
import { useAction, useResource } from '../hooks'

type Model = DTO<'Model'>
type Deployment = DTO<'Deployment'>
const profile='openai-chat-2024-08-06'
function deployment(provider?:DTO<'Connection'>):Deployment {
 return {id:'',provider:provider?.id??'',resource:provider?.resource??'',upstream:'',priority:0,weight:1,disabled:false,stream:true,tools:false,forced_tools:false,json_mode:false,json_schema:false,dimensions:false}
}
export function Models() {
 const models=useResource<Model[]>('models'),connections=useResource<DTO<'Connection'>[]>('provider-connections')
 const state=useResource<DTO<'State'>>('state')
 const [editing,setEditing]=useState<Model|null|undefined>(undefined),[draft,setDraft]=useState<number|null>(null)
 return <>
  <PageHeader title="逻辑模型" description="一个公开 alias 对应多个 Deployment。权重、能力、价格与显式降级一起保存在配置快照中。"><button className="primary" disabled={!connections.data?.length||!state.data} onClick={()=>setEditing(null)}>新增逻辑模型</button></PageHeader>
  <div className="notice">所有修改先创建草稿，不直接修改在线配置。前往「配置发布」验证并发布。较小 priority 优先，weight 用于同优先级的确定性加权选路；重试与故障切换共用 dispatch 上限。修改现有 Deployment 的连接或上游绑定会被拒绝，请创建新 ID。</div>
  {draft!==null&&<p role="status">草稿 #{draft} 已创建，请前往「配置发布」验证并确认发布。</p>}
  <ErrorNotice error={models.error??connections.error??state.error}/>
  <Panel title="已发布模型">{models.isPending?<Loading/>:<DataTable rows={models.data??[]} rowKey={r=>r.id} columns={[
   {label:'公开模型 / 类型',cell:r=><><code>{r.id}</code><span className="sub">{r.kind??'chat'}</span></>},
   {label:'能力 / 限额',cell:r=><>{r.max_input_bytes} bytes / {r.max_output_tokens} tokens<span className="sub">{[r.stream?'SSE':'非流式',r.tools?'Tools':'',r.forced_tools?'强制工具':''].filter(Boolean).join(' · ')}</span></>},
   {label:'部署 / 价格',cell:r=><div>{r.deployments?.map(d=><div key={d.id}><code>{d.id}</code> · {d.provider} / {d.upstream}<span className="sub">{d.disabled?'已禁用':`priority ${d.priority} · weight ${d.weight}`} · {d.price?`${moneyMicros(d.price.input_micros_per_million)} / ${moneyMicros(d.price.output_micros_per_million)} 每百万 tokens${d.price.demo?'（演示）':''}`:'未定价'}</span></div>)}</div>},
   {label:'跨模型降级',cell:r=>r.fallbacks?.join(' → ')||'关闭'},
   {label:'操作',cell:r=><button disabled={!connections.data||!state.data} onClick={()=>setEditing(r)}>编辑 {r.id}</button>},
  ]}/>}</Panel>
  {editing!==undefined&&connections.data&&state.data&&<ModelForm initial={editing} connections={connections.data} desired={state.data.desired_revision} close={()=>setEditing(undefined)} saved={id=>{setDraft(id);setEditing(undefined)}}/>}
 </>
}
function ModelForm({initial,connections,desired,close,saved}:{initial:Model|null;connections:DTO<'Connection'>[];desired:number;close:()=>void;saved:(id:number)=>void}) {
 const [value,setValue]=useState<Model>(()=>initial?structuredClone(initial):{id:'',kind:'chat',provider:'',upstream:'',max_input_bytes:32768,max_output_tokens:1024,stream:true,tools:false,forced_tools:false,cost_rank:1,quality_tier:1,deployments:[deployment(connections[0])]})
 const [error,setError]=useState<Error|null>(null),action=useAction()
 const deployments=value.deployments??[]
 function update(index:number,changes:Partial<Deployment>){setValue(v=>({...v,deployments:v.deployments?.map((d,i)=>i===index?{...d,...changes}:d)}))}
 async function submit(e:FormEvent) {
  e.preventDefault();setError(null)
  if(!deployments.length||new Set(deployments.map(d=>d.id)).size!==deployments.length){setError(new Error('至少一个部署，且 Deployment ID 必须唯一'));return}
  const result=await action.run(async()=>{
   const current=await api.data<DTO<'Revision'>>(`config-revisions/${desired}`)
   if(!initial&&current.document.models.some(m=>m.id===value.id))throw new Error('模型 ID 已存在，请刷新后编辑')
   if(initial&&!current.document.models.some(m=>m.id===initial.id))throw new Error('该模型已从当前配置移除，请刷新后重试')
   const model={...value,provider:deployments[0].provider,upstream:deployments[0].upstream,stream:deployments.some(d=>!d.disabled&&d.stream),tools:deployments.some(d=>!d.disabled&&d.tools),forced_tools:deployments.some(d=>!d.disabled&&d.forced_tools)}
   const models=initial?current.document.models.map(m=>m.id===initial.id?model:m):[...current.document.models,model]
   return api.data<DTO<'Revision'>>('config-revisions',{method:'POST',body:{source_revision:desired,document:{...current.document,models}}})
  })
  if(result)saved(result.id)
 }
 return <Modal title={initial?`编辑模型 ${initial.id}`:'新增逻辑模型'} onClose={()=>{if(!action.pending)close()}}><form onSubmit={e=>void submit(e)}><div className="form-grid">
  <label>逻辑模型 ID<input value={value.id} disabled={!!initial} required pattern="[a-zA-Z0-9][a-zA-Z0-9_.@:\-]{0,127}" maxLength={128} onChange={e=>setValue({...value,id:e.target.value})}/></label>
  <label>模型类型<select value={value.kind??'chat'} onChange={e=>{const nextKind=e.target.value;setValue({...value,kind:nextKind,max_output_tokens:nextKind==='embedding'?0:1024,deployments:nextKind==='embedding'?deployments.map(d=>({...d,stream:false,tools:false,forced_tools:false,json_mode:false,json_schema:false,structured_profile:''})):deployments})}}><option value="chat">Chat</option><option value="embedding">Embedding</option></select></label>
  <label>最大输入 bytes<input type="number" min="1" max="2097152" required value={value.max_input_bytes} onChange={e=>setValue({...value,max_input_bytes:Number(e.target.value)})}/></label>
  <label>最大输出 tokens<input type="number" min={value.kind==='embedding'?0:1} max="1000000" required value={value.max_output_tokens} onChange={e=>setValue({...value,max_output_tokens:Number(e.target.value)})}/></label>
  <label>成本排序<input type="number" min="0" max="10000" value={value.cost_rank} onChange={e=>setValue({...value,cost_rank:Number(e.target.value)})}/></label><label>质量等级<input type="number" min="0" max="10000" value={value.quality_tier} onChange={e=>setValue({...value,quality_tier:Number(e.target.value)})}/></label>
  <label className="full">显式跨模型降级（逗号分隔，留空关闭）<input defaultValue={value.fallbacks?.join(', ')??''} onChange={e=>setValue({...value,fallbacks:e.target.value.split(',').map(s=>s.trim()).filter(Boolean)})} maxLength={2048}/></label>
 </div>
 {deployments.map((d,i)=><fieldset key={i}><legend>Deployment {i+1}</legend><div className="form-grid">
  <label>Deployment ID {i+1}<input required value={d.id} maxLength={256} onChange={e=>update(i,{id:e.target.value})}/></label>
  <label>Provider 连接 {i+1}<select required value={d.provider} onChange={e=>{const c=connections.find(item=>item.id===e.target.value);if(c)update(i,{provider:c.id,resource:c.resource})}}>{connections.map(c=><option key={c.id} value={c.id}>{c.id} · {c.format} · 池 {c.resource}</option>)}</select></label>
  <label className="full">上游模型 {i+1}<input required maxLength={256} value={d.upstream} onChange={e=>update(i,{upstream:e.target.value})}/></label>
  <label>优先级 {i+1}<input type="number" min="0" max="1000" value={d.priority} required onChange={e=>update(i,{priority:Number(e.target.value)})}/></label>
  <label>权重 {i+1}<input type="number" min="1" max="10000" value={d.weight} required onChange={e=>update(i,{weight:Number(e.target.value)})}/></label>
  {(['stream','tools','forced_tools','json_mode','json_schema','dimensions','disabled'] as const).map(key=><label className="check" key={key}><input type="checkbox" checked={d[key]} onChange={e=>{const next={...d,[key]:e.target.checked};const structured=next.json_mode||next.json_schema;update(i,{[key]:e.target.checked,...((key==='json_mode'||key==='json_schema')?{structured_profile:structured?profile:''}:{})})}}/>{({stream:'SSE',tools:'工具调用',forced_tools:'强制工具',json_mode:'JSON Object',json_schema:'Strict JSON Schema',dimensions:'自定义向量维度',disabled:'禁用部署'})[key]} {i+1}</label>)}
  {(d.json_mode||d.json_schema)&&<p className="help full">仅 OpenAI 原生 profile {profile}，首版限非流式；操作员需确认上游兼容。</p>}
  <label className="check full"><input type="checkbox" checked={!!d.price} onChange={e=>update(i,{price:e.target.checked?{version:'',input_micros_per_million:0,output_micros_per_million:0,demo:false}:undefined})}/>配置价格 {i+1}（不配置 = 未定价，不是免费）</label>
  {d.price&&<><label>价格版本 {i+1}<input required maxLength={128} value={d.price.version} onChange={e=>update(i,{price:{...d.price!,version:e.target.value}})}/></label><label className="check"><input type="checkbox" checked={d.price.demo} onChange={e=>update(i,{price:{...d.price!,demo:e.target.checked}})}/>演示价格 {i+1}</label>{(['input_micros_per_million','output_micros_per_million'] as const).map((key,n)=><label key={key}>{n?'输出':'输入'} USD micros / 百万 tokens {i+1}<input type="number" min="0" max="9007199254740991" step="1" required value={d.price![key]} onChange={e=>update(i,{price:{...d.price!,[key]:Number(e.target.value)}})}/></label>)}</>}
 </div><div className="form-actions"><button type="button" disabled={deployments.length<2} onClick={()=>setValue({...value,deployments:deployments.filter((_,index)=>index!==i)})}>移除此 Deployment {i+1}</button></div></fieldset>)}
 <button type="button" disabled={deployments.length>=32} onClick={()=>setValue({...value,deployments:[...deployments,deployment(connections[0])]})}>添加 Deployment</button>
 <ErrorNotice error={error??action.error}/><div className="form-actions"><button type="button" disabled={action.pending} onClick={close}>取消</button><button className="primary" type="submit" disabled={action.pending}>创建配置草稿</button></div></form></Modal>
}
