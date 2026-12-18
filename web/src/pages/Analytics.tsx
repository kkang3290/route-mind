import { useState, useEffect, useRef } from 'react'
import { init, use as installCharts, type EChartsType } from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'
import { LineChart, BarChart } from 'echarts/charts'
import {
  GridComponent,
  TooltipComponent,
  LegendComponent,
} from 'echarts/components'
import { api, moneyMicros, count, type DTO } from '../api/client'
import { DataTable, ErrorNotice, Loading, Panel } from '../components'
import { useResource } from '../hooks'
installCharts([
  GridComponent,
  TooltipComponent,
  LegendComponent,
  LineChart,
  BarChart,
  CanvasRenderer,
])
type Row = DTO<'Statistics'>
const priced = (r: Row) =>
  r.attempts > 0 && r.unpriced + r.unknown < r.attempts
const expense = (r: Row) => (priced(r) ? moneyMicros(r.cost_micros) : '—')

const dimensions: Record<string, string> = {
  minute: '分钟',
  hour: '小时',
  day: '天',
  archive: '归档月份',
  model: '模型',
  provider: 'Provider',
  deployment: 'Deployment',
  group: '用户组',
  user: '用户',
}
const format = (value: string, time: boolean) =>
  time
    ? new Date(Number(value) * 1000)
        .toISOString()
        .slice(5, 16)
        .replace('T', ' ')
    : value || '未归组'
function Chart({ rows, time }: { rows: Row[]; time: boolean }) {
  const target = useRef<HTMLDivElement>(null)
  const chartRef = useRef<EChartsType | null>(null)
  useEffect(() => {
    const el = target.current
    if (!el) return
    const chart = init(el)
    chartRef.current = chart
    const observer = new ResizeObserver(() => chart.resize())
    observer.observe(el)
    return () => {
      observer.disconnect()
      chart.dispose()
      chartRef.current = null
    }
  }, [])
  useEffect(() => {
    const chart = chartRef.current
    if (!chart || !rows.length) return
    const style = getComputedStyle(document.documentElement)
    const muted = style.getPropertyValue('--muted').trim() || '#737b86'
    const line = style.getPropertyValue('--line').trim() || '#e1e0d9'
    chart.setOption({
      color: ['#2678d2', '#009982'],
      animation: false,
      grid: { top: 52, left: 64, right: 60, bottom: 50 },
      tooltip: { trigger: 'axis', renderMode: 'richText' },
      legend: { top: 8, textStyle: { color: muted } },
      xAxis: {
        type: 'category',
        data: rows.map((r) => format(r.label, time)),
        axisLabel: { hideOverlap: true, color: muted },
        axisLine: { lineStyle: { color: line } },
      },
      yAxis: [
        { type: 'value', minInterval: 1, axisLabel: { color: muted }, splitLine: { lineStyle: { color: line } } },
        { type: 'value', splitLine: { show: false }, axisLabel: { color: muted } },
      ],
      series: [
        {
          name: '上游调用',
          type: time && rows.length > 1 ? 'line' : 'bar',
          barMaxWidth: 48,
          showSymbol: rows.length < 28,
          data: rows.map((r) => r.attempts),
        },
        {
          name: '费用 USD',
          type: 'line',
          yAxisIndex: 1,
          showSymbol: rows.length < 28,
          data: rows.map((r) =>
            priced(r) ? Number(r.cost_micros) / 1e6 : null,
          ),
        },
      ],
    })
  }, [rows, time])
  return (
    <div
      className="usage-chart"
      ref={target}
      role="img"
      aria-label="上游调用和费用趋势，详情见下表"
    />
  )
}
export default function Analytics({
  project,
  maxDays,
  personal,
}: {
  project: string
  maxDays: number
  personal: boolean
}) {
  const [days, setDays] = useState(String(Math.min(7, maxDays))),
    [dimension, setDimension] = useState('day'),
    [filter, setFilter] = useState<Record<string, string>>({})
  const archive = dimension === 'archive'
  const params: Record<string, string> = archive
    ? { project_id: project, days: '1', model: filter.model ?? '' }
    : { project_id: project, days, ...filter }
  const attemptsOnly = archive || !!filter.provider || !!filter.deployment
  const path = personal ? 'me/usage?' : 'analytics?'
  const query = (d: string) =>
    path + new URLSearchParams({ ...params, dimension: d })
  const list = useResource<DTO<'Report'>>(query(dimension), 60000)
  const total = useResource<DTO<'Report'>>(
    query(archive ? 'archive' : 'total'),
    60000,
  )
  const data = list.data,
    rows = data?.rows ?? [],
    totals = total.data?.rows[0]
  const time = ['minute', 'hour', 'day'].includes(dimension)
  const [exporting, setExporting] = useState(false)
  const [exportError, setExportError] = useState<Error | null>(null)
  const exportAbort = useRef<AbortController | null>(null)
  useEffect(() => () => exportAbort.current?.abort(), [])
  async function download() {
    if (exporting) return
    exportAbort.current?.abort()
    const controller = new AbortController()
    exportAbort.current = controller
    setExporting(true)
    setExportError(null)
    try {
      let job = await api.data<DTO<'Export'>>('reports', {
        method: 'POST',
        body: { ...params, days: Number(params.days), dimension, personal },
        signal: controller.signal,
      })
      for (let n = 0; n < 60 && !job.report; n++) {
        if (job.status === 'failed')
          throw new Error('报表多次生成失败，请稍后重新导出。')
        await new Promise<void>((resolve, reject) => {
          const timer = setTimeout(resolve, 1000)
          controller.signal.addEventListener(
            'abort',
            () => {
              clearTimeout(timer)
              reject(new DOMException('Aborted', 'AbortError'))
            },
            { once: true },
          )
        })
        job = await api.data<DTO<'Export'>>(
          'reports?id=' + encodeURIComponent(job.id),
          { signal: controller.signal },
        )
      }
      if (job.status === 'failed')
        throw new Error('报表多次生成失败，请稍后重新导出。')
      if (!job.report) throw new Error('报表生成超时，请检查后台任务状态。')
      if (controller.signal.aborted) return
      const a = document.createElement('a')
      a.download = 'route-mind-' + dimension + '.json'
      a.href = URL.createObjectURL(
        new Blob([JSON.stringify(job.report, null, 2)], {
          type: 'application/json',
        }),
      )
      a.click()
      setTimeout(() => URL.revokeObjectURL(a.href), 1000)
    } catch (err) {
      if (!controller.signal.aborted) {
        setExportError(err instanceof Error ? err : new Error('导出失败'))
      }
    } finally {
      if (exportAbort.current === controller) {
        exportAbort.current = null
        setExporting(false)
      }
    }
  }
  return (
    <>
      <form
        className="filters report-filters"
        onSubmit={(e) => {
          e.preventDefault()
          const submitted = Object.fromEntries(
            Array.from(new FormData(e.currentTarget), ([k, v]) => [
              k,
              String(v).trim(),
            ]),
          )
          setFilter((prev) => (archive ? { ...prev, ...submitted } : submitted))
        }}
      >
        <label>
          时间窗口
          <select
            disabled={archive}
            value={days}
            onChange={(e) => {
              setDays(e.target.value)
              if (dimension === 'minute') setDimension('hour')
            }}
          >
            {[...new Set([1, 7, maxDays])].filter((n) => n <= maxDays).map((n) => (
              <option key={n} value={n}>
                最近 {n} 天
              </option>
            ))}
          </select>
        </label>
        <label>
          按维度分析
          <select
            value={dimension}
            onChange={(e) => setDimension(e.target.value)}
          >
            {Object.entries(dimensions)
              .filter(([k]) => !personal || k !== 'archive')
              .map(([d, name]) => (
                <option
                  key={d}
                  value={d}
                  disabled={d === 'minute' && days !== '1'}
                >
                  {name}
                </option>
              ))}
          </select>
        </label>
        <label>
          模型
          <input name="model" placeholder="所有模型" />
        </label>
        <label>
          Provider
          <input
            disabled={archive}
            name="provider"
            placeholder="所有 Provider"
          />
        </label>
        <label>
          Deployment
          <input disabled={archive} name="deployment" placeholder="所有部署" />
        </label>
        <label>
          用户组
          <input disabled={archive} name="group_id" placeholder="用户组 ID" />
        </label>
        {!personal && (
          <label>
            用户
            <input disabled={archive} name="user_id" placeholder="用户 ID" />
          </label>
        )}
        <button className="primary">筛选</button>
      </form>
      <ErrorNotice error={exportError ?? list.error ?? total.error} />
      {!archive &&
        (attemptsOnly || ['provider', 'deployment'].includes(dimension)) && (
          <small>
            Provider 与 Deployment
            只记录上游调用。对应行不统计入口请求和活跃用户。
          </small>
        )}
      {archive && (
        <small>
          最近 24 个月已归档的结算数据，按 UTC
          月份汇总。近期尚未归档的调用请切换至天或小时查看。
        </small>
      )}
      {totals && !archive && (
        <div className="stats">
          <article>
            <span>入口请求</span>
            <strong>{attemptsOnly ? '—' : count(totals.requests)}</strong>
            <small>
              成功率{' '}
              {totals.requests
                ? ((totals.successes / totals.requests) * 100).toFixed(2) + '%'
                : '—'}
            </small>
          </article>
          <article>
            <span>已知预估费用</span>
            <strong>{expense(totals)}</strong>
            <small>
              未定价 {totals.unpriced} · 未知用量 {totals.unknown}
            </small>
          </article>
          <article>
            <span>Token</span>
            <strong>{count(totals.tokens)}</strong>
            <small>上游调用 {count(totals.attempts)} 次</small>
          </article>
          <article>
            <span>活跃用户 · {days} 天</span>
            <strong>{attemptsOnly ? '—' : count(totals.active)}</strong>
            <small>按个人账号去重</small>
          </article>
        </div>
      )}
      <Panel
        title={personal ? '个人调用与费用' : '项目调用与费用'}
        aside={
          <div className="report-meta">
            {data && (
              <small>
                {data.source} · UTC · 同步延迟 {data.lag_seconds} 秒
              </small>
            )}
            <button
              type="button"
              onClick={() => void download()}
              disabled={exporting || !data}
            >
              {exporting ? '生成中…' : '导出 JSON'}
            </button>
          </div>
        }
      >
        {list.isPending ? (
          <Loading />
        ) : (
          <>
            {rows.length > 0 && (
              <Chart
                rows={time || archive ? rows : rows.slice(0, 15)}
                time={time}
              />
            )}
            <DataTable
              rows={rows}
              rowKey={(r) => r.label}
              columns={[
                {
                  label: dimensions[dimension],
                  cell: (r) => format(r.label, time),
                },
                {
                  label: '请求',
                  cell: (r) =>
                    attemptsOnly ||
                    ['provider', 'deployment'].includes(dimension)
                      ? '—'
                      : count(r.requests),
                },
                { label: '上游调用', cell: (r) => count(r.attempts) },
                { label: 'Token', cell: (r) => count(r.tokens) },
                { label: '费用', cell: expense },
                {
                  label: '平均首字',
                  cell: (r) =>
                    r.first_token_ms
                      ? r.first_token_ms.toFixed(0) + ' ms'
                      : '—',
                },
                {
                  label: '未知 / 未定价',
                  cell: (r) => r.unknown + ' / ' + r.unpriced,
                },
              ]}
            />
          </>
        )}
      </Panel>
    </>
  )
}
