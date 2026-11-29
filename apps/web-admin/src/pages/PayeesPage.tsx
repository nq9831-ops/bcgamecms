import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate } from '../lib/format'
import type { PayeeVerification } from '../lib/types'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

export function PayeesPage() {
  const [tenant, setTenant] = useState('t1')
  const [status, setStatus] = useState('1')
  const [items, setItems] = useState<PayeeVerification[]>([])
  const [next, setNext] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const controllerRef = useRef<AbortController | null>(null)
  const load = useCallback(async (cursor = '', append = false) => {
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    setError('')
    try {
      const page = await api.payeeVerifications({ tenant_id: tenant, status, cursor, limit: 50 }, controller.signal)
      if (controller.signal.aborted) return
      setItems((current) => append ? [...current, ...page.items] : page.items)
      setNext(page.next_cursor)
    } catch (cause) { if (!controller.signal.aborted) setError(errorMessage(cause)) }
  }, [tenant, status])
  useEffect(() => { setItems([]); setNext(''); void load(); return () => controllerRef.current?.abort() }, [load])

  async function review(item: PayeeVerification, approve: boolean) {
    const rejectCode = approve ? '' : window.prompt('拒绝原因码')
    if (!approve && !rejectCode?.trim()) return
    setBusy(true); setError(''); setNotice('')
    try { await api.reviewPayeeVerification(item.payee_id, { tenant_id: item.tenant_id, approve, reject_code: rejectCode?.trim() }); setNotice(`收款账户 ${item.payee_id} 已审核`); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  return <><PageHeader title="收款账户验证" subtitle="审核用户提交的收款账户 · 拒绝会撤销已验证状态" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="1">待审核</option><option value="2">已通过</option><option value="3">已拒绝</option></select></label><button className="button primary">查询</button></form>
      <StateBlock loading={false} error={error} empty={!items.length}><div className="table-wrap"><table><thead><tr><th>账户</th><th>用户</th><th>状态</th><th>提交时间</th><th>操作</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td><code>{item.payee_id}</code></td><td>{item.user_id}</td><td>{item.status}</td><td>{formatDate(item.submitted_at)}</td><td>{item.status === 1 && <div className="record-actions"><button className="button primary small" disabled={busy} onClick={() => void review(item, true)}>通过</button><button className="button danger-outline small" disabled={busy} onClick={() => void review(item, false)}>拒绝</button></div>}</td></tr>)}</tbody></table></div></StateBlock><Pagination next={next} loading={busy} onLoad={() => void load(next, true)} /></section></>
}
