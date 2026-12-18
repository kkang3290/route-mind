import { useState, type FormEvent } from 'react'
import { useQuery } from '@tanstack/react-query'
import { api, count, dateTime, moneyMicros, type DTO } from '../api/client'
import { DataTable, Empty, ErrorNotice, Loading, PageHeader, Panel } from '../components'
import { useAction } from '../hooks'
export function Policies(){
 const [scope,setScope]=useState('projects'),[id,setId]=useState('default'),[selected,setSelected]=useState(''),[savedTarget,setSavedTarget]=useState('')
 const query=useQuery({queryKey:['admin','policy',selected],queryFn:({signal})=>api.data<DTO<'PolicyRecord'>>(`policies/${selected}`,{signal}),enabled:!!selected})
 function load(e:FormEvent){e.preventDefault();const trimmed=id.trim();const target=`${scope}/${encodeURIComponent(trimmed)}`;setSavedTarget('');if(selected===target)void query.refetch();else setSelected(target)}
 return <><PageHeader title="配额与预算" description="租户 → 项目 → 用户组 → 主体 → Key → 模型逐层约束。实时修改采用 CAS，不需要发布路由配置。"/><div className="notice"><strong>预算是预估，不是供应商账单硬上限</strong><p>请求 RPM 每个入口请求计一次；attempt RPM 和 TPM 包含 decision、重试和切换。固定 UTC 分钟 / UTC 自然月；未知用量保留预留，缺失价格的有预算路线拒绝派发。0 表示本层不限额，上级约束仍然有效。</p></div><form className="filters" onSubmit={load}><label>策略层级<select value={scope} onChange={e=>setScope(e.target.value)}><option value="tenants">租户</option><option value="projects">项目</option><option value="groups">用户组</option><option value="principals">主体</option><option value="keys">API Key</option></select></label><label>资源 ID<input value={id} onChange={e=>setId(e.target.value)} required maxLength={128}/></label><button type="submit">加载策略</button></form><ErrorNotice error={query.error}/>{!selected?<Empty>选择策略层级和资源 ID，查看或调整实时约束。</Empty>:query.isPending?<Loading/>:query.data&&<PolicyEditor key={`${selected}:${query.data.revision}`} value={query.data} saved={savedTarget===selected} onSaved={()=>setSavedTarget(selected)} onDirty={()=>setSavedTarget('')}/>}</>
}
function PolicyEditor({value,saved,onSaved,onDirty}:{value:DTO<'PolicyRecord'>;saved:boolean;onSaved:()=>void;onDirty:()=>void}){
 const action=useAction(),[localError,setLocalError]=useState<Error|null>(null)
 const fields=[['request_rpm','入口请求 / 分钟',100000000],['attempt_rpm','上游 attempt / 分钟',100000000],['tpm','预估 Token / 分钟',1000000000000],['monthly_budget_micros','月度预算（USD micros）',1000000000000000]] as const
 async function submit(e:FormEvent<HTMLFormElement>){e.preventDefault();const f=new FormData(e.currentTarget),policy:DTO<'Policy'>={...value.policy};setLocalError(null);onDirty()
  try{for(const [key]of fields){const n=Number(f.get(key));if(!Number.isSafeInteger(n)||n<0)throw new Error('限额必须是安全范围内的非负整数');policy[key]=n}const models=JSON.parse(String(f.get('models')));if(models===null||Array.isArray(models)||typeof models!=='object')throw new Error('模型策略必须是 JSON 对象');policy.models=models}catch(e){setLocalError(e instanceof Error?e:new Error('无效策略'));return}
  const result=await action.run(()=>api.data<DTO<'PolicyRecord'>>(`policies/${value.scope}/${encodeURIComponent(value.id)}`,{method:'PUT',body:{revision:value.revision,policy}}));if(result)onSaved()
 }
 return <><Panel title="当前层消耗与预留"><div className="panel-body help">这是加载时的账户快照，不是可充值余额。金额按 UTC 自然月，其余按 UTC 固定分钟；跨月未决金额继续约束新月份。上级和按模型细分账户仍独立约束。</div><DataTable rows={value.accounts??[]} rowKey={a=>a.metric} columns={[
 {label:'指标',cell:a=>({requests:'入口请求',attempts:'上游 attempt',tokens:'预估 Token',cost:'预估费用（USD）'})[a.metric]??a.metric},
 {label:'当前窗口起点',cell:a=>dateTime(a.window_start)},
 {label:'已使用',cell:a=>a.metric==='cost'?moneyMicros(a.used):count(a.used)},
 {label:'当前预留',cell:a=>a.metric==='cost'?moneyMicros(a.reserved):count(a.reserved)},
 {label:'跨月未决预留',cell:a=>a.metric==='cost'?moneyMicros(a.carried_reserved):'—'},
 ]}/></Panel><Panel title={`${value.scope} / ${value.id}`} aside={<span className="muted">实时策略 v{value.revision}</span>}><form className="panel-body" onSubmit={e=>void submit(e)}><div className="form-grid">{fields.map(([key,label,max])=><label key={key}>{label}<input name={key} type="number" min="0" max={max} step="1" defaultValue={value.policy[key]??0} required/></label>)}<div className="help full">当前层月度预算：{value.policy.monthly_budget_micros?moneyMicros(value.policy.monthly_budget_micros):'不限额'}。修改限额不会清空已使用和已预留金额。</div><label className="full">按模型细分策略（JSON）<textarea className="editor" name="models" maxLength={32768} defaultValue={JSON.stringify(value.policy.models??{},null,2)} spellCheck={false}/><span className="help">格式：逻辑模型 ID → request_rpm / attempt_rpm / tpm / monthly_budget_micros。</span></label><label className="check full"><input type="checkbox" required/>确认更新实时策略，保留既有消耗和预留</label></div><ErrorNotice error={localError??action.error}/>{saved&&<p role="status">策略已更新，下一次准入生效。</p>}<div className="form-actions"><button className="primary" disabled={action.pending} type="submit">{action.pending?'正在保存…':'保存策略'}</button></div></form></Panel></>
}
