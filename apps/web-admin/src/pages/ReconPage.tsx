import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney, today } from '../lib/format'
import type { ReconEntry } from '../lib/types'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

const operatorID = 'web-admin'

export function ReconPage() {
  const [file, setFile] = useState<File>()
  const [channel, setChannel] = useState('bank')
  const [currency, setCurrency] = useState('USD')
  const [date, setDate] = useState(today())
  const [items, setItems] = useState<ReconEntry[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [entry, setEntry] = useState<ReconEntry>()
  const [busy, setBusy] = useState(false)
  const { tenant, setTenant } = useTenant()
  const load = useCallback(async (cursor = '', append = false) => {
    setLoading(true); setError('')
    try {
      const page = await api.reconEntries({ tenant_id: tenant, cursor, limit: 50 })
      setItems((current) => append ? [...current, ...page.items] : page.items)
      setNext(page.next_cursor)
    } catch (cause) { setError(errorMessage(cause)) } finally { setLoading(false) }
  }, [tenant])
  // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
  useEffect(() => { void load() }, [load])

  async function importBatch(event: FormEvent) {
    event.preventDefault()
    if (!file) { setError('请选择 CSV 文件'); return }
    if (!channel.trim() || !date) { setError('通道与日期不能为空'); return }
    setBusy(true); setError('')
    const body = new FormData()
    body.append('file', file)
    body.append('tenant_id', tenant)
    body.append('channel_id', channel.trim())
    body.append('biz_date', date)
    body.append('currency', currency)
    body.append('date', date)
    try {
      const result = await api.importRecon(body)
      setNotice(`导入成功 · 批次 ${result.batch_id}`)
      await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  async function close() {
    if (!entry) return
    setBusy(true)
    try {
      await api.closeRecon(entry.id, { tenant_id: entry.tenant_id, operator_id: operatorID, resolution: '运营核查完成' })
      setNotice(`条目 ${entry.id} 已关闭`); setEntry(undefined); await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  return <><PageHeader title="对账管理" subtitle="CSV 批次导入 · 通道流水核查 · 差异条目闭环" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar import-form" noValidate onSubmit={(event) => void importBatch(event)}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label><label>CSV 文件<input type="file" accept=".csv,text/csv" onChange={(event) => setFile(event.target.files?.[0])} required /></label><label>通道 ID<input value={channel} onChange={(event) => setChannel(event.target.value)} required /></label><label>币种<select value={currency} onChange={(event) => setCurrency(event.target.value)}><option>USD</option><option>USDT</option><option>JPY</option></select></label><label>日期<input type="date" value={date} onChange={(event) => setDate(event.target.value)} required /></label><button className="button primary" disabled={busy}>{busy ? '导入中…' : '导入批次'}</button></form></section>
    <section className="panel"><div className="panel-head"><h2>对账条目</h2><button className="button secondary" onClick={() => void load()}>刷新</button></div><StateBlock loading={loading && !items.length} error="" empty={!items.length}><div className="table-wrap"><table><thead><tr><th>条目</th><th>批次</th><th>金额</th><th>通道订单</th><th>匹配结果</th><th>时间</th><th>操作</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td>#{item.id}</td><td>{item.batch_id}</td><td>{formatMoney(item.channel_amount_minor ?? item.platform_amount_minor ?? 0, item.currency)}</td><td>{item.channel_order_id ?? item.platform_order_id ?? '—'}</td><td><span className="status-pill">{item.closed_at ? 'closed' : item.match_result}</span></td><td>{formatDate(item.created_at)}</td><td>{!item.closed_at && item.match_result !== 'matched' && <button className="button danger-outline small" onClick={() => setEntry(item)}>关闭条目</button>}</td></tr>)}</tbody></table></div></StateBlock><Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section>
    {entry && <ConfirmDialog title="确认关闭对账条目？" description="关闭后条目将进入已闭环状态，请确认已完成账实核查。" confirmLabel="确认关闭" danger busy={busy} onConfirm={() => void close()} onCancel={() => setEntry(undefined)}><p className="confirm-ref">#{entry.id} · {formatMoney(entry.channel_amount_minor ?? entry.platform_amount_minor ?? 0, entry.currency)}</p></ConfirmDialog>}
  </>
}
