import { useCallback, useEffect, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney, today } from '../lib/format'
import type { DailyReport, Metric } from '../lib/types'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, StateBlock } from '../components/UI'

export function ReportsPage() {
  const [date, setDate] = useState(today())
  const [currency, setCurrency] = useState('USD')
  const [report, setReport] = useState<DailyReport>()
  const [metrics, setMetrics] = useState<Metric[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const { tenant, setTenant } = useTenant()
  const load = useCallback(async () => {
    setLoading(true); setError('')
    try { const [daily, dictionary] = await Promise.all([api.daily({ tenant_id: tenant, date, currency }), api.metrics()]); setReport(daily); setMetrics(dictionary) }
    catch (cause) { setError(errorMessage(cause)) } finally { setLoading(false) }
  }, [date, currency, tenant])
  // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
  useEffect(() => { void load() }, [load])
  const values: Array<[string, number]> = report ? [
    ['充值金额', report.deposit_amount_minor], ['提现金额', report.withdrawal_amount_minor], ['净充值', report.net_deposit_minor],
    ['总投注额', report.stake_amount_minor], ['已结算投注额', report.settled_stake_amount_minor], ['派彩金额', report.payout_amount_minor], ['GGR', report.ggr_minor],
  ] : []
  return <><PageHeader title="日报表" subtitle="UTC 自然日聚合 · 多币种需显式选择币种" />
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label><label>日期<input type="date" value={date} onChange={(event) => setDate(event.target.value)} required /></label><label>币种<select value={currency} onChange={(event) => setCurrency(event.target.value)}><option>USD</option><option>USDT</option><option>JPY</option></select></label><button className="button primary">生成报表</button></form></section>
    {error && <Notice tone="danger">{error}</Notice>}
    <StateBlock loading={loading} error="" empty={false}>
      {report && <><div className="report-meta"><span>{report.tenant_id} · {report.date} · {report.currency}</span><span>生成于 {formatDate(report.generated_at)}</span></div><section className="metric-grid report-grid">{values.map(([label, value]) => <article className="metric-card" key={label}><span>{label}</span><strong>{formatMoney(value, report.currency)}</strong></article>)}</section><section className="panel counts-panel"><h2>业务笔数</h2><div><span>充值 <strong>{report.deposit_count}</strong></span><span>提现 <strong>{report.withdrawal_count}</strong></span><span>注单 <strong>{report.bet_count}</strong></span><span>已结算注单 <strong>{report.settled_bet_count}</strong></span></div></section></>}
      <section className="panel"><div className="panel-head"><h2>指标口径字典</h2><span className="badge">{metrics.length}</span></div><div className="table-wrap"><table><thead><tr><th>代码</th><th>名称</th><th>分类</th><th>公式</th><th>负责人</th></tr></thead><tbody>{metrics.map((metric) => <tr key={metric.code}><td><code>{metric.code}</code></td><td>{metric.name}</td><td>{metric.category}</td><td>{metric.formula}</td><td>{metric.owner} · v{metric.version}</td></tr>)}</tbody></table></div></section>
    </StateBlock>
  </>
}
