import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney } from '../lib/format'
import type { Diff } from '../lib/types'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

export function DiffsPage() {
  const [tenant, setTenant] = useState('t1')
  const [status, setStatus] = useState('1')
  const [items, setItems] = useState<Diff[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const controllerRef = useRef<AbortController | null>(null)
  const load = useCallback(async (cursor = '', append = false) => {
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    setLoading(true); setError('')
    try {
      const page = await api.diffs({ tenant_id: tenant, status, cursor, limit: 20 }, controller.signal)
      if (controller.signal.aborted) return
      setItems((current) => append ? [...current, ...page.items] : page.items); setNext(page.next_cursor)
    } catch (cause) { if (!controller.signal.aborted) setError(errorMessage(cause)) } finally { if (!controller.signal.aborted) setLoading(false) }
  }, [tenant, status])
  useEffect(() => { void load(); return () => controllerRef.current?.abort() }, [load])

  async function run(action: 'request' | 'approve' | 'reject' | 'close', item: Diff) {
    const reason = action === 'reject' || action === 'close' ? window.prompt(action === 'reject' ? '拒绝原因' : '闭环说明') : ''
    if ((action === 'reject' || action === 'close') && !reason?.trim()) return
    setBusy(true); setError(''); setNotice('')
    try {
      if (action === 'request') await api.requestDiffCredit(item.id, { tenant_id: item.tenant_id })
      if (action === 'approve') await api.approveDiffCredit(item.id, { tenant_id: item.tenant_id })
      if (action === 'reject') await api.rejectDiff(item.id, { tenant_id: item.tenant_id, reason: reason!.trim() })
      if (action === 'close') await api.closeDiff(item.id, { tenant_id: item.tenant_id, resolution: reason!.trim() })
      setNotice(`差异 #${item.id} 已处理`)
      await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  return <><PageHeader title="差异池" subtitle="账实差异核查 · 申请补单 · 双人复核 · 拒绝与闭环" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="1">待处理</option><option value="2">待复核</option><option value="3">已关闭</option></select></label><button className="button primary">查询</button></form>
      <StateBlock loading={loading && !items.length} error={error} empty={!items.length}><div className="table-wrap"><table><thead><tr><th>ID</th><th>订单</th><th>用户</th><th>差异金额</th><th>类型</th><th>状态</th><th>创建时间</th><th>操作</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td>#{item.id}</td><td>{item.order_id ?? '—'}</td><td>{item.user_id ?? '—'}</td><td className="danger-text">{formatMoney(item.diff_minor, item.currency ?? 'USD')}</td><td>{item.type}</td><td><span className="status-pill">{item.status}</span></td><td>{formatDate(item.created_at)}</td><td><div className="record-actions">{item.status === 1 && <button className="button primary small" disabled={busy} onClick={() => void run('request', item)}>申请补单</button>}{item.status === 2 && <button className="button primary small" disabled={busy} onClick={() => void run('approve', item)}>复核通过</button>}{item.status !== 3 && <><button className="button danger-outline small" disabled={busy} onClick={() => void run('reject', item)}>拒绝</button><button className="button secondary small" disabled={busy} onClick={() => void run('close', item)}>关闭</button></>}</div></td></tr>)}</tbody></table></div></StateBlock>
      <Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section></>
}
