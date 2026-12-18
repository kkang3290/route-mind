import { useMemo, useState, type FormEvent } from 'react'
import { api, count, dateTime, moneyMicros, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, Modal, PageHeader, Pagination, Panel, Status } from '../components'
import { useAction, useList } from '../hooks'

export function Requests() {
 const [days,setDays]=useState('1'),[project,setProject]=useState(''),[model,setModel]=useState(''),[status,setStatus]=useState('')
 const [now,setNow]=useState(()=>new Date())
 const filters=new URLSearchParams({from:new Date(now.getTime()-Number(days)*86400000).toISOString(),to:now.toISOString(),project_id:project,model,state:status}).toString()
 const query=useList<DTO<'RequestRecord'>>('requests',filters)
 const [request,setRequest]=useState<DTO<'RequestRecord'>|null>(null),[attempt,setAttempt]=useState<DTO<'AttemptRecord'>|null>(null)
 return <>
  <PageHeader title="请求账本" description="只保存调用元数据；入口请求、上游执行、下游交付与用量完整性分别记录。不会把中断的 HTTP 200 当作完整成功。"/>
  <div className="filters"><label>时间范围<select value={days} onChange={e=>setDays(e.target.value)}><option value="1">最近 24 小时</option><option value="7">最近 7 天</option><option value="30">最近 30 天</option></select></label><label>项目 ID<input value={project} onChange={e=>setProject(e.target.value)} maxLength={128}/></label><label>逻辑模型<input value={model} onChange={e=>setModel(e.target.value)} maxLength={128}/></label><label>执行状态<select value={status} onChange={e=>setStatus(e.target.value)}><option value="">全部</option><option value="completed">已完成</option><option value="failed">失败</option><option value="running">执行中</option><option value="cancelled">已取消</option><option value="unknown">用量未知</option></select></label><button onClick={()=>{query.first();setNow(new Date())}}>刷新</button></div>
  <ErrorNotice error={query.error}/>
  <Panel title="入口请求">{query.isPending?<Loading/>:<DataTable rows={query.data?.data??[]} rowKey={r=>r.id} columns={[
   {label:'开始时间 / 请求 ID',cell:r=><>{dateTime(r.started_at)}<code className="sub">{r.id}</code></>},
   {label:'项目 / 主体',cell:r=><>{r.project_id}<code className="sub">{r.principal_id}</code></>},
   {label:'模型 / 路由',cell:r=><>{r.model}<code className="sub">{r.route}{r.stream?' · SSE':''}</code></>},
   {label:'执行 / 交付',cell:r=><><Status value={r.status}/><span className="sub"><Status value={r.delivery}/></span></>},
   {label:'HTTP / 错误',cell:r=><>{r.http_status||'—'}<code className="sub">{r.error_code}</code></>},
   {label:'详情',cell:r=><button onClick={()=>setRequest(r)}>查看请求 {r.id}</button>},
  ]}/>}<Pagination cursor={query.cursor} nextCursor={query.data?.next_cursor} pending={query.isFetching} next={query.next} first={query.first}/></Panel>
  {request&&!attempt&&<Modal title={`请求 ${request.id}`} onClose={()=>setRequest(null)}><dl className="detail-list"><dt>配置 / Key / Run</dt><dd>#{request.config_revision} / {request.key_id} / {request.run_id??'—'}</dd><dt>执行与交付</dt><dd><Status value={request.status}/> <Status value={request.delivery}/></dd></dl><AttemptList request={request} select={setAttempt}/></Modal>}
  {attempt&&<AttemptDetail value={attempt} onClose={()=>setAttempt(null)}/>}
 </>
}
function AttemptList({request,select}:{request:DTO<'RequestRecord'>;select:(v:DTO<'AttemptRecord'>)=>void}) {
 const filters=useMemo(()=>{
  const started=new Date(request.started_at).getTime()
  const from=new Date(started-60000).toISOString()
  const to=new Date(Math.max(Date.now(),started+86400000)).toISOString()
  return new URLSearchParams({from,to}).toString()
 },[request.started_at])
 const query=useList<DTO<'AttemptRecord'>>(`requests/${encodeURIComponent(request.id)}/attempts`,filters)
 return <><ErrorNotice error={query.error}/>{query.isPending?<Loading/>:<DataTable rows={query.data?.data??[]} rowKey={r=>r.id} columns={[
  {label:'模型 / 部署',cell:r=><>{r.model}<code className="sub">{r.deployment}</code></>},
  {label:'Provider / 阶段',cell:r=><>{r.provider}<span className="sub">{r.phase}</span></>},
  {label:'状态 / 用量',cell:r=><><Status value={r.state}/><span className="sub">{r.usage_known?`${count(r.input_tokens)} 输入 / ${count(r.output_tokens)} 输出`:'未知，不按零计费'}</span></>},
  {label:'已知费用 / 预留（USD）',cell:r=><>{r.cost_micros===null?'未结算或未定价':moneyMicros(r.cost_micros)}<span className="sub">{moneyMicros(r.reserved_cost_micros)}</span></>},
  {label:'详情',cell:r=><button onClick={()=>select(r)}>查看 attempt {r.id}</button>},
 ]}/>}<Pagination cursor={query.cursor} nextCursor={query.data?.next_cursor} pending={query.isFetching} next={query.next} first={query.first}/></>
}
function AttemptDetail({value,onClose}:{value:DTO<'AttemptRecord'>;onClose:()=>void}) {
 const events=useList<DTO<'LedgerEvent'>>(`attempts/${encodeURIComponent(value.id)}/events`)
 const [correction,setCorrection]=useState<{usage:{known:boolean;input_tokens:number;output_tokens:number};reason:string}|null>(null)
 const action=useAction()
 const [error,setError]=useState<Error|null>(null),[settled,setSettled]=useState(false)
 async function reconcile(){if(!correction)return;const done=await action.run(async()=>{await api.data(`attempts/${encodeURIComponent(value.id)}/reconciliations`,{method:'POST',body:{version:value.version,...correction}});return true});if(done){setSettled(true);setCorrection(null)}}
 function prepare(e:FormEvent<HTMLFormElement>) {
  e.preventDefault();const f=new FormData(e.currentTarget)
  const input=Number(f.get('input')),output=Number(f.get('output')),reason=String(f.get('reason')).trim()
  if(!Number.isSafeInteger(input)||!Number.isSafeInteger(output)||input<0||output<0||input>1e12||output>1e12||reason.length<8){setError(new Error('请提供有界的真实用量和至少 8 字符的证据说明'));return}
  setError(null);setCorrection({usage:{known:true,input_tokens:input,output_tokens:output},reason})
 }
 return <Modal title={`Attempt ${value.id}`} onClose={onClose}>
  <dl className="detail-list"><dt>执行</dt><dd><Status value={value.state}/> · CAS v{value.version} · 配置 #{value.config_revision}</dd><dt>部署 / Provider / 额度池</dt><dd>{value.deployment} / {value.provider} / {value.resource}</dd><dt>耗时 / 首 Token</dt><dd>{(value.duration_ns/1e9).toFixed(3)} s / {value.first_token_ns?(value.first_token_ns/1e9).toFixed(3)+' s':'—'}</dd><dt>上游请求 ID</dt><dd>{value.result?.upstream_request_id??'—'}</dd></dl>
  <div className="notice">用量未知时保留原预留，不能仅因请求过期退款。对账必须以已核实的供应商记录为依据；系统保留原始观测和修正审计，不会重放模型。</div>
  {!settled&&value.state==='unknown'&&<form onSubmit={prepare} onChange={()=>setCorrection(null)}><div className="form-grid"><label>已核实输入 Token<input name="input" type="number" min="0" max="1000000000000" step="1" required/></label><label>已核实输出 Token<input name="output" type="number" min="0" max="1000000000000" step="1" required/></label><label className="full">对账原因 / 证据引用<textarea name="reason" minLength={8} maxLength={1000} required/></label></div><ErrorNotice error={error}/><div className="form-actions"><button type="submit">提交对账</button></div></form>}
  {correction&&!settled&&<Modal title="修正未知用量" onClose={()=>{if(!action.pending)setCorrection(null)}}><p>输入 {correction.usage.input_tokens} / 输出 {correction.usage.output_tokens} Token；此操作调整预算账户并产生审计证据。</p><ErrorNotice error={action.error}/><div className="form-actions"><button disabled={action.pending} onClick={()=>setCorrection(null)}>取消</button><button className="danger" disabled={action.pending} onClick={()=>void reconcile()}>确认提交对账</button></div></Modal>}
  {settled&&<p role="status">对账已提交。关闭并刷新请求以查看新的账本版本。</p>}
  <Panel title="追加账本事件"><ErrorNotice error={events.error}/>{events.isPending?<Loading/>:<DataTable rows={events.data?.data??[]} rowKey={r=>r.id} columns={[{label:'时间',cell:r=>dateTime(r.created_at)},{label:'事件',cell:r=><code>{r.kind}</code>},{label:'元数据',cell:r=><pre>{JSON.stringify(r.data,null,2)}</pre>}]}/>}<Pagination cursor={events.cursor} nextCursor={events.data?.next_cursor} pending={events.isFetching} next={events.next} first={events.first}/></Panel>
 </Modal>
}
