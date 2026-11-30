import { useEffect, useState } from 'react'
import { api, DEFAULT_TENANT_ID, errorMessage } from '../lib/api'
import { formatDate, formatMoney, today } from '../lib/format'
import type { DailyReport, Metric } from '../lib/types'
import { Notice, PageHeader, StateBlock } from '../components/UI'

export function DashboardPage() {
  const [daily, setDaily] = useState<DailyReport>()
  const [metrics, setMetrics] = useState<Metric[]>([])
  const [diffCount, setDiffCount] = useState<number>()
  const [pendingCount, setPendingCount] = useState<number>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  async function load() {
    setLoading(true)
    setError('')
    try {
      const [report, dictionary, diffs, pending1, pending2] = await Promise.all([
        api.daily({ tenant_id: DEFAULT_TENANT_ID, date: today(), currency: 'USD' }), api.metrics(),
        api.diffs({ tenant_id: DEFAULT_TENANT_ID, status: 1, limit: 1 }),
        api.withdrawals({ tenant_id: DEFAULT_TENANT_ID, status: 1, limit: 1 }),
        api.withdrawals({ tenant_id: DEFAULT_TENANT_ID, status: 2, limit: 1 }),
      ])
      setDaily(report); setMetrics(dictionary); setDiffCount(diffs.items.length); setPendingCount(pending1.items.length + pending2.items.length)
    } catch (cause) { setError(errorMessage(cause)) } finally { setLoading(false) }
  }
  useEffect(() => { void load() }, [])

  const cards = [
    ['今日充值', daily ? formatMoney(daily.deposit_amount_minor, daily.currency || 'USD') : '—', `${daily?.deposit_count ?? '—'} 笔 · 已入账`],
    ['今日提现', daily ? formatMoney(daily.withdrawal_amount_minor, daily.currency || 'USD') : '—', `${daily?.withdrawal_count ?? '—'} 笔 · 已打款`],
    ['今日注单', String(daily?.bet_count ?? '—'), `已结算 ${daily?.settled_bet_count ?? '—'} 笔`],
    ['待处理差异', diffCount === undefined ? '—' : diffCount > 0 ? `${diffCount}+` : '0', '首屏计数 · 待处理'],
    ['待审提现', pendingCount === undefined ? '—' : pendingCount > 0 ? `${pendingCount}+` : '0', '首屏计数 · 等待审批'],
  ]
  return <>
    <PageHeader title="运营总览" subtitle={`UTC 日报 · ${today()} · 金额按币种精度展示`} actions={<button className="button secondary" onClick={() => void load()}>刷新数据</button>} />
    <StateBlock loading={loading} error={error} empty={false}>
      <section className="metric-grid" aria-label="今日运营指标">{cards.map(([label, value, hint]) => <article className="metric-card" key={label}><span>{label}</span><strong>{value}</strong><small>{hint}</small></article>)}</section>
      <div className="content-grid">
        <section className="panel"><div className="panel-head"><h2>资金与游戏摘要</h2><span className="badge">UTC DAILY</span></div><dl className="summary-list">
          <div><dt>净充值</dt><dd>{daily ? formatMoney(daily.net_deposit_minor, daily.currency || 'USD') : '—'}</dd></div>
          <div><dt>总投注额</dt><dd>{daily ? formatMoney(daily.stake_amount_minor, daily.currency || 'USD') : '—'}</dd></div>
          <div><dt>已结算 GGR</dt><dd>{daily ? formatMoney(daily.ggr_minor, daily.currency || 'USD') : '—'}</dd></div>
          <div><dt>报表生成时间</dt><dd>{formatDate(daily?.generated_at)}</dd></div>
        </dl></section>
        <section className="panel"><div className="panel-head"><h2>指标字典</h2><span className="badge">{metrics.length} METRICS</span></div><div className="metric-dictionary">{metrics.length ? metrics.map((metric) => <article key={metric.code}><strong>{metric.name}</strong><code>{metric.code}</code><p>{metric.definition}</p><small>{metric.owner} · v{metric.version}</small></article>) : <Notice tone="info">指标字典为空</Notice>}</div></section>
      </div>
    </StateBlock>
  </>
}
