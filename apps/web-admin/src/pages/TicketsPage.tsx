import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate } from '../lib/format'
import type { Ticket } from '../lib/types'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

const statusNames: Record<number, string> = { 1: '待处理', 2: '处理中', 3: '已解决', 4: '已关闭' }

export function TicketsPage() {
  const [items, setItems] = useState<Ticket[]>([])
  const [next, setNext] = useState('')
  const [selected, setSelected] = useState<Ticket>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [reply, setReply] = useState('')
  const [closing, setClosing] = useState(false)
  const [busy, setBusy] = useState(false)
  const [loadingMessages, setLoadingMessages] = useState(false)
  const { tenant, setTenant } = useTenant()
  const load = useCallback(async (cursor = '', append = false) => {
    setLoading(true); setError('')
    try {
      const page = await api.tickets({ tenant_id: tenant, cursor, limit: 50 })
      setItems((current) => append ? [...current, ...page.items] : page.items)
      setNext(page.next_cursor)
      if (page.items[0]) {
        const detail = await api.ticket(page.items[0].id)
        setSelected((current) => current ?? detail)
      }
    }
    catch (cause) { setError(errorMessage(cause)) } finally { setLoading(false) }
  }, [tenant])
  // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
  useEffect(() => { void load() }, [load])
  async function open(ticket: Ticket) {
    try { setSelected(await api.ticket(ticket.id)) } catch (cause) { setError(errorMessage(cause)) }
  }
  async function updateStatus(status: number) {
    if (!selected) return
    setBusy(true); setError('')
    try {
      const updated = await api.updateTicket(selected.id, status)
      setSelected({ ...selected, ...updated }); setClosing(false); setNotice(`工单已${statusNames[status]}`); await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  async function loadMessages() {
    if (!selected?.next_message_cursor) return
    setLoadingMessages(true)
    try {
      const page = await api.ticket(selected.id, { message_cursor: selected.next_message_cursor })
      setSelected({ ...selected, messages: [...(selected.messages ?? []), ...(page.messages ?? [])], next_message_cursor: page.next_message_cursor })
    } catch (cause) { setError(errorMessage(cause)) } finally { setLoadingMessages(false) }
  }
  async function send(event: FormEvent) {
    event.preventDefault()
    if (!selected || !reply.trim()) return
    setBusy(true); setError('')
    try { await api.sendTicketMessage(selected.id, { sender_type: 2, body: reply.trim(), is_internal: false }); setReply(''); setSelected(await api.ticket(selected.id)); setNotice('消息已发送'); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  return <><PageHeader title="客服工单" subtitle="租户工单列表 · 状态流转 · 消息留痕" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label><button className="button primary">查询</button></form></section>
    <div className="ticket-layout"><section className="panel ticket-list"><StateBlock loading={loading} error="" empty={!items.length}><div className="card-list">{items.map((ticket) => <button className={`ticket-item ${selected?.id === ticket.id ? 'selected' : ''}`} key={ticket.id} onClick={() => void open(ticket)}><span className="status-pill">{statusNames[ticket.status]}</span><strong>{ticket.subject}</strong><code>{ticket.ticket_no}</code><small>{formatDate(ticket.created_at)}</small></button>)}</div></StateBlock><Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section>
      <section className="panel ticket-detail">{selected ? <><div className="panel-head"><div><h2>{selected.subject}</h2><p className="muted">{selected.ticket_no} · {selected.user_id}</p></div><span className="status-pill">{statusNames[selected.status]}</span></div><p className="ticket-description">{selected.description}</p><div className="message-list">{selected.messages?.map((message) => <article key={message.id}><div><strong>{message.sender_type === 2 ? '客服' : '用户'}</strong><time>{formatDate(message.created_at)}</time></div><p>{message.body}</p></article>)}</div>{selected.next_message_cursor && <button className="button secondary" onClick={() => void loadMessages()} disabled={loadingMessages}>{loadingMessages ? '加载中…' : '加载更多消息'}</button>}<form className="reply-form" onSubmit={(event) => void send(event)}><label htmlFor="reply">回复内容</label><textarea id="reply" value={reply} onChange={(event) => setReply(event.target.value)} placeholder="输入回复内容" required /><div className="modal-actions"><button className="button primary" disabled={busy}>发送消息</button></div></form><div className="ticket-actions">{selected.status !== 3 && selected.status !== 4 && <button className="button secondary" onClick={() => void updateStatus(3)}>标记已解决</button>}{selected.status === 3 && <button className="button danger-outline" onClick={() => setClosing(true)}>关闭工单</button>}</div></> : <div className="state empty">选择左侧工单查看详情</div>}</section>
    </div>
    {closing && <ConfirmDialog title="确认关闭工单？" description="关闭后工单将进入最终状态，无法继续处理。" confirmLabel="确认关闭" danger busy={busy} onConfirm={() => void updateStatus(4)} onCancel={() => setClosing(false)} />}
  </>
}
