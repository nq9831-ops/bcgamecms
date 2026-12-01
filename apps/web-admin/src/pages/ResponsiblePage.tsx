import { useState, type FormEvent } from 'react'
import { ApiError, api, errorMessage } from '../lib/api'
import { useTenant } from '../lib/useTenant'
import { formatDate, formatMoney } from '../lib/format'
import type { RgCoolingDuration, RgLimitKind, RgLimitPeriod, RgStatus } from '../lib/types'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Notice, PageHeader, StateBlock } from '../components/UI'

const KIND_LABELS: Record<number, string> = { 1: '存款限额', 2: '亏损限额', 3: '投注限额', 4: '单次时长', 5: '每日时长' }
const PERIOD_LABELS: Record<number, string> = { 1: '日', 2: '周', 3: '月', 4: '单次会话' }
const RESTRICTION_LABELS: Record<number, string> = { 1: '冷静期', 2: '自我排除' }
// 与玩家端权威币种集合保持一致：web-h5 的 Currency 联合类型
// （apps/web-h5/src/lib/api/types.ts）= 'CNY' | 'USDT' | 'BTC'。
// 操作员必须能选中 BTC 才能查到玩家的 BTC 限额；USD 没有玩家能设置，故不提供。
const CURRENCIES = ['CNY', 'USDT', 'BTC']
const COOLING_OPTIONS: Array<{ value: RgCoolingDuration; label: string }> = [
  { value: '24h', label: '24 小时' },
  { value: '7d', label: '7 天' },
  { value: '30d', label: '30 天' },
]

// 409 RG_RESTRICTION_ACTIVE：已自我排除或活跃限制不可缩短。后台永远不提供解除入口。
const RESTRICTION_ACTIVE_MESSAGE = '无法修改已自我排除的用户（RG_RESTRICTION_ACTIVE）：限制生效期间不能代设限额或缩短冷静期，自我排除不可解除。'
// 409 RG_ADMIN_RELAX_FORBIDDEN：运营收紧口径，只能新增或调低限额，不能调高或移除。
const RELAX_FORBIDDEN_MESSAGE = '运营只能新增或调低限额，不能调高或移除已有限额（RG_ADMIN_RELAX_FORBIDDEN）。'

function rgErrorMessage(cause: unknown) {
  if (cause instanceof ApiError && cause.code === 'RG_RESTRICTION_ACTIVE') return RESTRICTION_ACTIVE_MESSAGE
  if (cause instanceof ApiError && cause.code === 'RG_ADMIN_RELAX_FORBIDDEN') return RELAX_FORBIDDEN_MESSAGE
  return errorMessage(cause)
}

function formatSeconds(total: number) {
  const hours = Math.floor(total / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const seconds = total % 60
  if (hours > 0) return `${hours} 小时 ${minutes} 分`
  if (minutes > 0) return `${minutes} 分 ${seconds} 秒`
  return `${seconds} 秒`
}

function limitValueText(kind: number, value: number, currency: string) {
  return kind === 4 || kind === 5 ? `${value} 秒` : formatMoney(value, currency)
}

// 剩余额度（value - used）：超限显示「已超限」，恰好用完显示 0；金额按 minor 格式化，
// 时长按秒/分格式化。null 表示无用量快照。
function remainingText(kind: number, remaining: number | null, currency: string) {
  if (remaining === null) return '—'
  if (remaining < 0) return '已超限'
  return kind === 4 || kind === 5 ? formatSeconds(remaining) : formatMoney(remaining, currency)
}

function periodsFor(kind: RgLimitKind): RgLimitPeriod[] {
  if (kind === 4) return [4]
  if (kind === 5) return [1]
  return [1, 2, 3]
}

type RgQuery = { id: string; tenantID: string; currency: string }

export function ResponsiblePage() {
  const { tenant, setTenant } = useTenant()
  const [userID, setUserID] = useState('')
  const [currency, setCurrency] = useState('CNY')
  const [query, setQuery] = useState<RgQuery | null>(null)
  const [status, setStatus] = useState<RgStatus | null>(null)
  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const [limitCurrency, setLimitCurrency] = useState('CNY')
  const [kind, setKind] = useState<RgLimitKind>(1)
  const [period, setPeriod] = useState<RgLimitPeriod>(1)
  const [value, setValue] = useState('')

  const [coolingOpen, setCoolingOpen] = useState(false)
  const [coolingDuration, setCoolingDuration] = useState<RgCoolingDuration>('24h')
  const [reason, setReason] = useState('')
  const [coolingError, setCoolingError] = useState('')

  async function load(next: RgQuery) {
    setLoading(true); setError('')
    try {
      const snapshot = await api.rgUser(next.id, next.tenantID, next.currency)
      setQuery(next)
      setStatus(snapshot)
      setLimitCurrency(snapshot.currency)
    } catch (cause) {
      setQuery(null)
      setStatus(null)
      setError(rgErrorMessage(cause))
    } finally { setLoading(false) }
  }

  function submitQuery(event: FormEvent) {
    event.preventDefault()
    const id = userID.trim()
    if (!id) { setError('请输入用户 ID'); return }
    setNotice('')
    void load({ id, tenantID: tenant.trim(), currency })
  }

  function changeKind(next: RgLimitKind) {
    setKind(next)
    const allowed = periodsFor(next)
    if (!allowed.includes(period)) setPeriod(allowed[0]!)
  }

  // 查询币种与状态快照一致时才能拿到该键的当前生效限额；换币种后前端
  // 不再本地拦截，由服务端按同一收紧规则裁定（RG_ADMIN_RELAX_FORBIDDEN）。
  const activeLimit = status && limitCurrency === status.currency
    ? status.limits.find((item) => item.kind === kind && item.period === period)
    : undefined

  async function submitLimit(event: FormEvent) {
    event.preventDefault()
    if (!query || !status) return
    const trimmed = value.trim()
    if (trimmed === '') { setError('请输入限额值：运营只能新增或调低限额，不能移除玩家已有限额。'); return }
    const minor = Number(trimmed)
    if (!Number.isInteger(minor) || minor < 0) { setError('限额值必须为非负整数（金额 minor 或时长秒数）'); return }
    if (activeLimit && minor > activeLimit.value) {
      setError(`只能设置不高于当前生效限额（${limitValueText(kind, activeLimit.value, status.currency)}）的值：运营不能调高或移除限额。`)
      return
    }
    setBusy(true); setError(''); setNotice('')
    try {
      await api.rgSetLimit(query.id, { tenant_id: query.tenantID, currency: limitCurrency, kind, period, value: minor })
      setNotice('已生效')
      setValue('')
      await load(query)
    } catch (cause) { setError(rgErrorMessage(cause)) } finally { setBusy(false) }
  }

  function openCooling() {
    setReason('')
    setCoolingError('')
    setCoolingDuration('24h')
    setCoolingOpen(true)
  }

  async function confirmCooling() {
    if (!query) return
    const text = reason.trim()
    if (!text) { setCoolingError('请填写原因'); return }
    setBusy(true); setCoolingError(''); setError(''); setNotice('')
    try {
      await api.rgForceCooling(query.id, { tenant_id: query.tenantID, duration: coolingDuration, reason: text })
      setCoolingOpen(false)
      setNotice('已提交')
      await load(query)
    } catch (cause) {
      setCoolingOpen(false)
      setError(rgErrorMessage(cause))
    } finally { setBusy(false) }
  }

  return <><PageHeader title="负责任博彩" subtitle="玩家限制查询 · 代设限额 · 强制冷静期 · 自我排除不可解除" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel">
      <form className="filter-bar" onSubmit={submitQuery}>
        <label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label>
        <label>用户 ID<input value={userID} onChange={(event) => setUserID(event.target.value)} placeholder="玩家用户 ID" /></label>
        <label>币种<select value={currency} onChange={(event) => setCurrency(event.target.value)}>{CURRENCIES.map((item) => <option key={item} value={item}>{item}</option>)}</select></label>
        <button className="button primary" disabled={loading}>查询</button>
      </form>
      {loading && <StateBlock loading>{null}</StateBlock>}
      {!status && !loading && <p className="muted">输入用户 ID 查询负责任博彩状态</p>}
    </section>
    {status && <>
      {status.marketing_blocked && <Notice tone="info">该用户已自我排除：不能修改限额、不能缩短限制，后台不提供解除操作。</Notice>}
      <section className="panel"><h2>活跃限制</h2>
        {status.restrictions.length === 0 ? <p className="muted">无活跃限制</p> : <div className="table-wrap"><table><thead><tr><th>类型</th><th>开始时间</th><th>结束时间</th><th>原因</th></tr></thead><tbody>{status.restrictions.map((item) => <tr key={item.id}><td><span className="status-pill">{RESTRICTION_LABELS[item.kind] ?? item.kind}</span></td><td>{formatDate(item.starts_at)}</td><td>{item.ends_at ? formatDate(item.ends_at) : '永久'}</td><td>{item.reason || '—'}</td></tr>)}</tbody></table></div>}
      </section>
      <section className="panel"><h2>生效限额</h2>
        {status.limits.length === 0 ? <p className="muted">未设置限额</p> : <div className="table-wrap"><table><thead><tr><th>种类</th><th>周期</th><th>值</th><th>剩余</th></tr></thead><tbody>{status.limits.map((item) => <tr key={`${item.kind}-${item.period}`}><td>{KIND_LABELS[item.kind] ?? item.kind}</td><td>{PERIOD_LABELS[item.period] ?? item.period}</td><td>{limitValueText(item.kind, item.value, status.currency)}</td><td>{remainingText(item.kind, item.remaining, status.currency)}</td></tr>)}</tbody></table></div>}
      </section>
      <section className="panel"><h2>待生效变更</h2>
        {status.pending.length === 0 ? <p className="muted">无待生效变更</p> : <div className="table-wrap"><table><thead><tr><th>种类</th><th>周期</th><th>新值</th><th>生效时间</th></tr></thead><tbody>{status.pending.map((item) => <tr key={item.id}><td>{KIND_LABELS[item.kind] ?? item.kind}</td><td>{PERIOD_LABELS[item.period] ?? item.period}</td><td>{item.value === null ? '移除' : limitValueText(item.kind, item.value, status.currency)}</td><td>{formatDate(item.effective_at)}</td></tr>)}</tbody></table></div>}
      </section>
      <section className="panel"><h2>今日统计</h2>
        <dl className="summary-list">
          <div><dt>存款</dt><dd>{formatMoney(status.usage.deposits, status.currency)}</dd></div>
          <div><dt>投注</dt><dd>{formatMoney(status.usage.wagers, status.currency)}</dd></div>
          <div><dt>净输赢</dt><dd>{formatMoney(status.usage.net_minor, status.currency)}</dd></div>
          <div><dt>亏损</dt><dd>{formatMoney(status.usage.loss_minor, status.currency)}</dd></div>
          <div><dt>本次在线</dt><dd>{formatSeconds(status.usage.session_seconds)}</dd></div>
          <div><dt>今日在线</dt><dd>{formatSeconds(status.usage.daily_seconds)}</dd></div>
          <div><dt>未确认提醒</dt><dd>{status.reminders.length} 条</dd></div>
        </dl>
      </section>
      <section className="panel"><h2>代设限额</h2>
        <p className="muted">操作员设置即时生效（不受 24h 延迟约束），并写入审计；运营只能新增或调低限额，不能调高或移除；已自我排除的用户会被服务端拒绝。</p>
        <form className="form-stack" noValidate onSubmit={(event) => void submitLimit(event)}>
          <label>限额币种<select value={limitCurrency} onChange={(event) => setLimitCurrency(event.target.value)}>{CURRENCIES.map((item) => <option key={item} value={item}>{item}</option>)}</select></label>
          <label>种类<select value={kind} onChange={(event) => changeKind(Number(event.target.value) as RgLimitKind)}>{[1, 2, 3, 4, 5].map((item) => <option key={item} value={item}>{KIND_LABELS[item]}</option>)}</select></label>
          <label>周期<select value={period} onChange={(event) => setPeriod(Number(event.target.value) as RgLimitPeriod)}>{periodsFor(kind).map((item) => <option key={item} value={item}>{PERIOD_LABELS[item]}</option>)}</select></label>
          <label>限额值<input type="number" min={0} max={activeLimit?.value} step={1} value={value} onChange={(event) => setValue(event.target.value)} placeholder="金额 minor 整数；时长类为秒" /></label>
          <small className="muted">金额类为 minor 整数；时长类为秒（300–86400）。当前生效限额为 {activeLimit ? limitValueText(kind, activeLimit.value, limitCurrency) : '无（可直接新增）'}；只能设置不高于生效值的限额，不能留空移除。</small>
          <button className="button primary" disabled={busy}>设置限额</button>
        </form>
      </section>
      <section className="panel"><h2>强制冷静期</h2>
        <p className="muted">冷静期立即生效，期间禁止充值与投注；活跃限制只能延长，不能缩短或解除。</p>
        <button className="button danger-outline" disabled={busy} onClick={openCooling}>强制冷静期</button>
      </section>
    </>}
    {coolingOpen && <ConfirmDialog title="强制冷静期？" description="冷静期立即生效，期间禁止充值与投注；活跃限制只能延长，不能缩短或解除。" confirmLabel="确认" danger busy={busy} onConfirm={() => void confirmCooling()} onCancel={() => setCoolingOpen(false)}>
      <div className="form-stack">
        <label>时长<select value={coolingDuration} onChange={(event) => setCoolingDuration(event.target.value as RgCoolingDuration)}>{COOLING_OPTIONS.map((item) => <option key={item.value} value={item.value}>{item.label}</option>)}</select></label>
        <label>原因<textarea value={reason} onChange={(event) => setReason(event.target.value)} placeholder="填写强制冷静期原因（必填，写入审计）" /></label>
        {coolingError && <Notice tone="danger">{coolingError}</Notice>}
      </div>
    </ConfirmDialog>}
  </>
}