import { useCallback, useEffect, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate, formatMoney } from '../lib/format'
import type { Diff } from '../lib/types'
import { PageHeader, Pagination, StateBlock } from '../components/UI'

export function DiffsPage() {
  const [tenant, setTenant] = useState('t1')
  const [status, setStatus] = useState('1')
  const [items, setItems] = useState<Diff[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const load = useCallback(async (cursor = '', append = false) => {
    setLoading(true); setError('')
    try {
      const page = await api.diffs({ tenant_id: tenant, status, cursor, limit: 20 })
      setItems((current) => append ? [...current, ...page.items] : page.items); setNext(page.next_cursor)
    } catch (cause) { setError(errorMessage(cause)) } finally { setLoading(false) }
  }, [tenant, status])
  useEffect(() => { void load() }, [load])
  return <><PageHeader title="差异池" subtitle="账实差异只读核查 · 关闭能力等待 W20 提供契约" />
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><label>状态<select value={status} onChange={(event) => setStatus(event.target.value)}><option value="1">待处理</option><option value="2">待复核</option><option value="3">已关闭</option></select></label><button className="button primary">查询</button></form>
      <StateBlock loading={loading && !items.length} error={error} empty={!items.length}><div className="table-wrap"><table><thead><tr><th>ID</th><th>订单</th><th>用户</th><th>差异金额</th><th>类型</th><th>状态</th><th>创建时间</th></tr></thead><tbody>{items.map((item) => <tr key={item.id}><td>#{item.id}</td><td>{item.order_id ?? '—'}</td><td>{item.user_id ?? '—'}</td><td className="danger-text">{formatMoney(item.diff_minor, item.currency ?? 'USD')}</td><td>{item.type}</td><td><span className="status-pill">{item.status}</span></td><td>{formatDate(item.created_at)}</td></tr>)}</tbody></table></div></StateBlock>
      <Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section></>
}
