import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney } from '../lib/format'
import type { Bet, Deposit, Page, Withdrawal } from '../lib/types'
import { PageHeader, Pagination, StateBlock } from '../components/UI'

type Kind = 'deposits' | 'withdrawals' | 'bets'
type Item = Deposit | Withdrawal | Bet
const tabs: Array<[Kind, string]> = [['deposits', '充值'], ['withdrawals', '提现'], ['bets', '注单']]

export function OrdersPage() {
  const [kind, setKind] = useState<Kind>('deposits')
  const [tenant, setTenant] = useState('t1')
  const [status, setStatus] = useState('')
  const [items, setItems] = useState<Item[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const controllerRef = useRef<AbortController | null>(null)

  const load = useCallback(async (cursor = '', append = false) => {
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    setLoading(true); setError('')
    try {
      const query = { tenant_id: tenant.trim(), status, cursor, limit: 20 }
      const result = kind === 'deposits' ? await api.deposits(query, controller.signal) : kind === 'withdrawals' ? await api.withdrawals(query, controller.signal) : await api.bets(query, controller.signal)
      const page = result as Page<Item>
      if (controller.signal.aborted) return
      setItems((current) => append ? [...current, ...page.items] : page.items)
      setNext(page.next_cursor)
    } catch (cause) { if (!controller.signal.aborted) setError(errorMessage(cause)) } finally { if (!controller.signal.aborted) setLoading(false) }
  }, [kind, tenant, status])

  useEffect(() => { setItems([]); setNext(''); void load(); return () => controllerRef.current?.abort() }, [load])

  return <>
    <PageHeader title="订单查询" subtitle="跨业务订单统一查询 · 租户隔离 · 游标分页" />
    <section className="panel">
      <div className="tabs" role="tablist">{tabs.map(([value, label]) => <button role="tab" aria-selected={kind === value} className={kind === value ? 'active' : ''} key={value} onClick={() => { setKind(value); setStatus('') }}>{label}</button>)}</div>
      <form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}>
        <label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label>
        <label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="">全部状态</option>{kind === 'deposits' ? <><option value="1">待支付</option><option value="4">已入账</option></> : kind === 'withdrawals' ? <><option value="2">待审核</option><option value="5">已打款</option></> : <><option value="2">已接受</option><option value="4">已结算</option></>}</select></label>
        <button className="button primary">查询</button>
      </form>
      <StateBlock loading={loading && !items.length} error={error} empty={!items.length}>
        <div className="table-wrap"><table><thead><tr><th>订单 / 注单</th><th>租户</th><th>用户</th><th>{kind === 'bets' ? '游戏 / 投注额' : '金额'}</th><th>状态</th><th>时间</th></tr></thead><tbody>
          {items.map((item) => <tr key={item.id}><td><code>{item.id}</code></td><td>{item.tenant_id}</td><td>{item.user_id}</td><td>{'game_id' in item ? <>{item.game_id}<br /><span className="muted">{item.currency ? formatMoney(item.total_stake_minor, item.currency) : `${item.total_stake_minor} minor（币种未提供）`}</span></> : formatMoney(item.amount_minor, item.currency)}</td><td><span className="status-pill">{item.status}</span></td><td>{formatDate('placed_at' in item ? item.placed_at : item.created_at)}</td></tr>)}
        </tbody></table></div>
      </StateBlock>
      <Pagination next={next} loading={loading} onLoad={() => void load(next, true)} />
    </section>
  </>
}
