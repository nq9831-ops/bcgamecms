import { useCallback, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { useTenant } from '../lib/useTenant'
import { formatDate, formatMoney } from '../lib/format'
import type { Diff } from '../lib/types'
import { useCursorList } from '../lib/useCursorList'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

type ReasonAction = { action: 'reject' | 'close'; item: Diff }

export function DiffsPage() {
  const { tenant, setTenant } = useTenant()
  const [status, setStatus] = useState('1')
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const [action, setAction] = useState<ReasonAction>()
  const [reason, setReason] = useState('')

  const fetchPage = useCallback(
    (cursor: string, signal: AbortSignal) =>
      api.diffs({ tenant_id: tenant, status, cursor, limit: 20 }, signal),
    [tenant, status],
  )
  const { items, next, loading, error, setError, load } = useCursorList(fetchPage, {
    initialLoading: true,
  })

  async function run(action: 'request' | 'approve' | 'reject' | 'close', item: Diff, text = '') {
    setBusy(true); setError(''); setNotice('')
    try {
      if (action === 'request') await api.requestDiffCredit(item.id, { tenant_id: item.tenant_id })
      if (action === 'approve') await api.approveDiffCredit(item.id, { tenant_id: item.tenant_id })
      if (action === 'reject') await api.rejectDiff(item.id, { tenant_id: item.tenant_id, reason: text })
      if (action === 'close') await api.closeDiff(item.id, { tenant_id: item.tenant_id, resolution: text })
      setNotice(`差异 #${item.id} 已处理`)
      await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  function askReason(action: ReasonAction['action'], item: Diff) {
    setReason('')
    setAction({ action, item })
  }

  async function confirmReason() {
    if (!action) return
    const text = reason.trim()
    if (!text) return
    await run(action.action, action.item, text)
    setAction(undefined)
  }

  return <><PageHeader title="差异池" subtitle="账实差异核查 · 申请补单 · 双人复核 · 拒绝与闭环" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="1">待处理</option><option value="2">待复核</option><option value="3">已关闭</option></select></label><button className="button primary">查询</button></form>
      <StateBlock loading={loading && !items.length} error={error} empty={!items.length}><div className="table-wrap"><table><thead><tr><th>ID</th><th>订单</th><th>用户</th><th>差异金额</th><th>类型</th><th>状态</th><th>创建时间</th><th>操作</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td>#{item.id}</td><td>{item.order_id ?? '—'}</td><td>{item.user_id ?? '—'}</td><td className="danger-text">{formatMoney(item.diff_minor, item.currency ?? 'USD')}</td><td>{item.type}</td><td><span className="status-pill">{item.status}</span></td><td>{formatDate(item.created_at)}</td><td><div className="record-actions">{item.status === 1 && <button className="button primary small" disabled={busy} onClick={() => void run('request', item)}>申请补单</button>}{item.status === 2 && <button className="button primary small" disabled={busy} onClick={() => void run('approve', item)}>复核通过</button>}{item.status !== 3 && <><button className="button danger-outline small" disabled={busy} onClick={() => askReason('reject', item)}>拒绝</button><button className="button secondary small" disabled={busy} onClick={() => askReason('close', item)}>关闭</button></>}</div></td></tr>)}</tbody></table></div></StateBlock>
      <Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section>
    {action && <ConfirmDialog title={action.action === 'reject' ? '确认拒绝差异？' : '确认关闭差异？'} description={action.action === 'reject' ? '拒绝原因将写入审计记录。' : '闭环说明将写入审计记录。'} confirmLabel={action.action === 'reject' ? '确认拒绝' : '确认关闭'} danger={action.action === 'reject'} busy={busy} onConfirm={() => void confirmReason()} onCancel={() => setAction(undefined)}>
      <div className="form-stack"><label>{action.action === 'reject' ? '拒绝原因' : '闭环说明'}<textarea value={reason} onChange={(event) => setReason(event.target.value)} placeholder={action.action === 'reject' ? '填写拒绝原因' : '填写闭环说明'} /></label></div>
    </ConfirmDialog>}
  </>
}
