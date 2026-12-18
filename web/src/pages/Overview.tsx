import { useState } from 'react'
import { api, count, moneyMicros, type DTO } from '../api/client'
import { useQuery, keepPreviousData } from '@tanstack/react-query'
import { DataTable, Empty, ErrorNotice, Loading, PageHeader, Panel } from '../components'
import { useResource } from '../hooks'
export function Overview(){
 const [days,setDays]=useState('1'),[project,setProject]=useState('')
 const usage=useQuery({queryKey:['admin','usage',days,project],queryFn:({signal})=>{const to=new Date(),from=new Date(to.getTime()-Number(days)*86400000);return api.data<DTO<'UsageReport'>>(`usage?from=${from.toISOString()}&to=${to.toISOString()}${project?`&project_id=${encodeURIComponent(project)}`:''}`,{signal})},placeholderData:keepPreviousData})
 const state=useResource<DTO<'State'>>('state')
 const t=usage.data?.totals
 return <><PageHeader title="网关概览" description="从一次请求到每次上游调用，查看网关真实用量与核算状态。"><button onClick={()=>void usage.refetch()} disabled={usage.isFetching}>↻ 刷新数据</button></PageHeader>
 <div className="filters"><label>时间范围<select value={days} onChange={e=>setDays(e.target.value)}><option value="1">最近 24 小时</option><option value="7">最近 7 天</option><option value="30">最近 30 天</option></select></label><label>项目 ID<input value={project} placeholder="所有项目" onChange={e=>setProject(e.target.value)}/></label><span className="muted">UTC 整日聚合（范围向外取整）· 不主动探测付费模型</span></div>
 <ErrorNotice error={usage.error ?? state.error}/>{usage.isPending?<Loading/>:t&&<div className={usage.isFetching?'refreshing':''}>
 <div className="stats"><article><span>上游调用</span><strong>{count(t.attempts)}</strong><small>含 decision、重试与故障切换</small></article><article><span>已知预估费用 · USD</span><strong>{moneyMicros(t.cost_micros)}</strong><small>版本价格核算，不是供应商账单</small></article><article><span>已知 Token</span><strong>{count(t.input_tokens+t.output_tokens)}</strong><small>输入 {count(t.input_tokens)} / 输出 {count(t.output_tokens)}</small></article><article><span>待核对 / 未定价</span><strong>{count(t.unknown_count)} <em>/ {count(t.unpriced_count)}</em></strong><small>未知用量仍保留预算预留</small></article></div>
 <Panel title="模型用量" aside={<span className="muted">当前筛选范围</span>}>{t.attempts===0?<Empty>当前范围尚无上游调用。发布模型后，使用推理 Key 调用 API 即可在此查看真实记录。</Empty>:<DataTable rows={usage.data?.top_models??[]} rowKey={r=>r.model} columns={[{label:'逻辑模型',cell:r=><code>{r.model}</code>},{label:'上游调用',cell:r=>count(r.attempts)},{label:'Token',cell:r=>count(r.input_tokens+r.output_tokens)},{label:'已知预估费用',cell:r=>moneyMicros(r.cost_micros)},{label:'未知 / 未定价',cell:r=>`${r.unknown_count} / ${r.unpriced_count}`} ]}/>}</Panel>
 </div>}
 <div className="footnote">配置期望版本 <strong>#{state.data?.desired_revision??'—'}</strong> · {state.data?(state.data.draining?'正在排空，拒绝新推理请求':'正常准入'):'状态加载中'} · 发布成功不代表所有实例已经应用。</div></>
}
