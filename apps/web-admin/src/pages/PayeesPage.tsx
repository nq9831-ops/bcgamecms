import { useCallback, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate } from '../lib/format'
import type { PayeeVerification } from '../lib/types'
import { useCursorList } from '../lib/useCursorList'
import { useTenant } from '../lib/useTenant'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

export function PayeesPage() {
  const { tenant, setTenant } = useTenant()
  const [status, setStatus] = useState('1')
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const [action, setAction] = useState<PayeeVerification>()
  const [reason, setReason] = useState('')

  const fetchPage = useCallback(
    (cursor: string, signal: AbortSignal) =>
      api.payeeVerifications({ tenant_id: tenant, status, cursor, limit: 50 }, signal),
    [tenant, status],
  )
  const { items, next, error, setError, load } = useCursorList(fetchPage)

  async function review(item: PayeeVerification, approve: boolean, rejectCode = '') {
    setBusy(true); setError(''); setNotice('')
    try { await api.reviewPayeeVerification(item.payee_id, { tenant_id: item.tenant_id, approve, reject_code: approve ? '' : rejectCode }); setNotice(`收款账户 ${item.payee_id} 已审核`); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  async function confirmReject() {
    if (!action) return
    const text = reason.trim()
    if (!text) return
    await review(action, false, text)
    setAction(undefined)
  }

  return <><PageHeader title="收款账户验证" subtitle="审核用户提交的收款账户 · 拒绝会撤销已验证状态" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="1">待审核</option><option value="2">已通过</option><option value="3">已拒绝</option></select></label><button className="button primary">查询</button></form>
      <StateBlock loading={false} error={error} empty={!items.length}><div className="table-wrap"><table><thead><tr><th>账户</th><th>用户</th><th>状态</th><th>提交时间</th><th>操作</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td><code>{item.payee_id}</code></td><td>{item.user_id}</td><td>{item.status}</td><td>{formatDate(item.submitted_at)}</td><td>{item.status === 1 && <div className="record-actions"><button className="button primary small" disabled={busy} onClick={() => void review(item, true)}>通过</button><button className="button danger-outline small" disabled={busy} onClick={() => { setReason(''); setAction(item) }}>拒绝</button></div>}</td></tr>)}</tbody></table></div></StateBlock><Pagination next={next} loading={busy} onLoad={() => void load(next, true)} /></section>
    {action && <ConfirmDialog title="确认拒绝收款账户？" description="拒绝原因码将写入审计记录，并撤销该账户的已验证状态。" confirmLabel="确认拒绝" danger busy={busy} onConfirm={() => void confirmReject()} onCancel={() => setAction(undefined)}>
      <div className="form-stack"><label>拒绝原因码<input value={reason} onChange={(event) => setReason(event.target.value)} required /></label></div>
    </ConfirmDialog>}
  </>
}
