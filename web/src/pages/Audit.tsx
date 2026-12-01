import { useState } from 'react'
import { dateTime, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, Modal, PageHeader, Pagination, Panel } from '../components'
import { useList } from '../hooks'
export function Audit(){
 const [days,setDays]=useState('1'),[detail,setDetail]=useState<DTO<'AuditEvent'>|null>(null)
 const [now,setNow]=useState(()=>new Date());const filters=`from=${new Date(now.getTime()-Number(days)*86400000).toISOString()}&to=${now.toISOString()}`
 const query=useList<DTO<'AuditEvent'>>('audit-events',filters)
 return <><PageHeader title="管理审计" description="配置、权限、密钥与对账操作的追加记录。审计数据不包含完整凭据、提示词或模型输出。"/><div className="filters"><label>时间范围<select value={days} onChange={e=>setDays(e.target.value)}><option value="1">最近 24 小时</option><option value="7">最近 7 天</option><option value="30">最近 30 天</option></select></label><button onClick={()=>{query.first();setNow(new Date())}}>刷新</button></div><ErrorNotice error={query.error}/><Panel title="审计事件">{query.isPending?<Loading/>:<DataTable rows={query.data?.data??[]} rowKey={r=>r.id} columns={[{label:'时间',cell:r=>dateTime(r.created_at)},{label:'动作',cell:r=><code>{r.action}</code>},{label:'目标',cell:r=><code>{r.target}</code>},{label:'操作者 / 会话',cell:r=><code>{r.actor}</code>},{label:'详情',cell:r=><button onClick={()=>setDetail(r)}>查看事件</button>}]}/>}<Pagination cursor={query.cursor} nextCursor={query.data?.next_cursor} pending={query.isFetching} next={query.next} first={query.first}/></Panel>{detail&&<Modal title={`审计事件 #${detail.id}`} onClose={()=>setDetail(null)}><pre className="editor">{JSON.stringify(detail.data,null,2)}</pre><div className="form-actions"><button onClick={()=>setDetail(null)}>关闭</button></div></Modal>}</>
}
