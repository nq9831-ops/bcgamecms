import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney } from '../lib/format'
import type { Withdrawal } from '../lib/types'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

type Action = { type: 'approve' | 'reject' | 'payout' | 'query'; item: Withdrawal }
const operatorID = 'web-admin'
const payoutChannel = 'sandbox'
const payoutNames: Record<number, string> = { 1: '处理中', 2: '已成功', 3: '已失败', 4: '结果未知' }

export function WithdrawalsPage() {
  const [queue, setQueue] = useState<'pending' | 'paying'>('pending')
  const [items, setItems] = useState<Withdrawal[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [action, setAction] = useState<Action>()
  const [busy, setBusy] = useState(false)
  const { tenant, setTenant } = useTenant()
  const cursors = useRef<Record<number, string>>({})
  const requestId = useRef(0)
  const controllerRef = useRef<AbortController | null>(null)

  const load = useCallback(async (append = false) => {
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    const currentRequest = ++requestId.current
    const isCurrent = () => currentRequest === requestId.current && !controller.signal.aborted

    setLoading(true); setError('')
    if (!append) { setItems([]); cursors.current = {} }
    const statuses = queue === 'pending' ? [1, 2] : [3, 4]
    try {
      const pages = await Promise.all(statuses.map((status) => api.withdrawals({ tenant_id: tenant, status, cursor: cursors.current[status], limit: 50 }, controller.signal)))
      if (!isCurrent()) return
      pages.forEach((page, index) => { cursors.current[statuses[index]!] = page.next_cursor })
      const merged = pages.flatMap((page) => page.items).sort((a, b) => b.created_at.localeCompare(a.created_at))
      setItems((current) => append ? [...current, ...merged] : merged)
      setNext(statuses.map((status) => cursors.current[status]).find(Boolean) ?? '')
    } catch (cause) {
      if (isCurrent()) setError(errorMessage(cause))
    } finally {
      if (isCurrent()) setLoading(false)
    }
  }, [queue, tenant])
  useEffect(() => {
    // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
    void load()
    return () => {
      controllerRef.current?.abort()
      requestId.current += 1
    }
  }, [load])

  async function confirm() {
    if (!action) return
    setBusy(true); setError('')
    const scope = { tenant_id: action.item.tenant_id, operator_id: operatorID }
    try {
      if (action.type === 'approve') await api.approveWithdrawal(action.item.id, scope)
      if (action.type === 'reject') await api.rejectWithdrawal(action.item.id, { ...scope, reject_code: 'MANUAL_REVIEW', reject_note: '运营审核拒绝' })
      if (action.type === 'payout') {
        const result = await api.payout(action.item.id, { ...scope, channel: payoutChannel })
        setNotice(`打款已受理 · ${action.item.id} · ${payoutNames[result.status] ?? result.status}`)
      }
      if (action.type === 'query') {
        const result = await api.payoutResult(action.item.id, { ...scope, channel: payoutChannel })
        setNotice(`打款状态：${payoutNames[result.status] ?? result.status}${result.reference ? ` · ${result.reference}` : ''}`)
      }
      setAction(undefined)
      await load()
    } catch (cause) { setError(errorMessage(cause)); setAction(undefined) } finally { setBusy(false) }
  }

  const copy = {
    approve: ['确认审批通过？', '通过后提现将进入打款流程，请再次核对账户与金额。', '确认审批通过'],
    reject: ['确认拒绝提现？', '拒绝将终止该笔提现，操作会写入审计记录。', '确认拒绝'],
    payout: ['确认发起打款？', `将通过 ${payoutChannel} 通道执行真实资金操作，请确认收款账户与金额无误。`, '确认发起打款'],
    query: ['查询打款结果？', '将向支付通道查询该笔提现的最新处理状态。', '确认查询'],
  }[action?.type ?? 'approve']

  return <><PageHeader title="提现审批与打款" subtitle="待审状态 1/2 · 已通过 3 · 打款中 4 · 所有资金写操作二次确认" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label><button className="button primary">查询</button></form></section>
    <div className="tabs" role="tablist"><button role="tab" aria-selected={queue === 'pending'} className={queue === 'pending' ? 'active' : ''} onClick={() => setQueue('pending')}>待审队列</button><button role="tab" aria-selected={queue === 'paying'} className={queue === 'paying' ? 'active' : ''} onClick={() => setQueue('paying')}>打款中</button></div>
    <section className="panel"><StateBlock loading={loading && !items.length} error="" empty={!items.length}><div className="card-list">{items.map((item) => <article className="record-card" key={item.id}><div><code>{item.id}</code><p className="muted">{item.tenant_id} · {item.user_id} · {formatDate(item.created_at)}</p></div><div className="amount">{formatMoney(item.amount_minor, item.currency)}<small>手续费 {formatMoney(item.fee_minor, item.currency)}</small></div><div className="record-actions">{queue === 'pending' ? <><button className="button primary" onClick={() => setAction({ type: 'approve', item })}>审批通过</button><button className="button danger-outline" onClick={() => setAction({ type: 'reject', item })}>拒绝</button></> : <>{item.status === 3 && <button className="button primary" onClick={() => setAction({ type: 'payout', item })}>发起打款</button>}<button className="button secondary" onClick={() => setAction({ type: 'query', item })}>查询结果</button></>}</div></article>)}</div></StateBlock><Pagination next={next} loading={loading} onLoad={() => void load(true)} /></section>
    {action && <ConfirmDialog title={copy[0]} description={copy[1]} confirmLabel={copy[2]} danger={action.type === 'reject' || action.type === 'payout'} busy={busy} onConfirm={() => void confirm()} onCancel={() => setAction(undefined)}><p className="confirm-ref">{action.item.id} · {formatMoney(action.item.amount_minor, action.item.currency)}</p></ConfirmDialog>}
  </>
}
