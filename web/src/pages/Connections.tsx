import { useEffect, useState } from 'react'
import { dateTime, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, PageHeader, Panel } from '../components'
import { useResource } from '../hooks'
export function Connections(){
 const connections=useResource<DTO<'Connection'>[]>('provider-connections'),resources=useResource<DTO<'QuotaResource'>[]>('quota-resources')
 return <><PageHeader title="渠道与资源" description="操作员注册的可信连接和共享额度池。这里不展示、不修改 Provider 密钥，也不发起付费健康探测。"/><div className="notice"><strong>底层资源只读</strong><p>新增或重绑连接、端点、配额池需要排空并重启实例。可在线创建 Deployment 引用已注册资源；不能通过拆分 Deployment 放大共享额度。</p></div><ErrorNotice error={connections.error??resources.error}/><Panel title="Provider 连接">{connections.isPending?<Loading/>:<DataTable rows={connections.data??[]} rowKey={r=>r.id} columns={[{label:'连接 ID',cell:r=><code>{r.id}</code>},{label:'协议',cell:r=>r.format},{label:'端点（操作员配置）',cell:r=><code>{r.base_url}</code>},{label:'凭据环境引用',cell:r=><code>{r.credential_ref}</code>},{label:'额度资源',cell:r=><code>{r.resource}</code>}]}/>}</Panel><Panel title="共享额度资源">{resources.isPending?<Loading/>:<DataTable rows={resources.data??[]} rowKey={r=>r.id} columns={[{label:'资源池',cell:r=><code>{r.id}</code>},{label:'关联连接',cell:r=>r.providers.join(', ')}]}/>}</Panel></>
}
export function Instances({desired}:{desired?:number}){
 const instances=useResource<DTO<'Instance'>[]>('instances',5000)
 const [now,setNow]=useState(()=>Date.now())
 useEffect(()=>{const timer=setInterval(()=>setNow(Date.now()),5000);return ()=>clearInterval(timer)},[])
 const referenceNow=Math.max(now,instances.dataUpdatedAt)
 return <Panel title="实例应用状态" aside={<span className="muted">期望版本 #{desired??'—'}</span>}><ErrorNotice error={instances.error}/>{instances.isPending?<Loading/>:<DataTable rows={instances.data??[]} rowKey={r=>r.id} columns={[{label:'实例启动 ID',cell:r=><code>{r.id}</code>},{label:'已应用 / 期望',cell:r=><>{r.applied_revision??'—'} / {desired??'—'}<span className="sub">{r.applied_revision===desired&&!r.error_code?'版本一致':'尚未确认应用当前版本'}</span></>},{label:'资源 Epoch',cell:r=><code>{r.resource_epoch.slice(0,16)}…</code>},{label:'最后心跳',cell:r=><>{dateTime(r.heartbeat_at)}{referenceNow-new Date(r.heartbeat_at).getTime()>30000&&<span className="sub">⚠ 心跳已过期，不能视为在线</span>}</>},{label:'加载错误',cell:r=><code>{r.error_code||'—'}</code>}]}/>}</Panel>
}
