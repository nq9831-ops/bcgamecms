import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import { formatDate } from '../lib/format'
import type { Kyc } from '../lib/types'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Notice, PageHeader, Pagination, StateBlock } from '../components/UI'

export function KycPage() {
  const [tenant, setTenant] = useState('t1')
  const [appliedTenant, setAppliedTenant] = useState('t1')
  const [items, setItems] = useState<Kyc[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [action, setAction] = useState<{ type: 'approve' | 'reject'; item: Kyc }>()
  const [code, setCode] = useState('DOC_MISMATCH')
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [preview, setPreview] = useState<{ url: string; kind: string }>()
  const controllerRef = useRef<AbortController | null>(null)
  const load = useCallback(async (cursor = '', append = false) => {
    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    setLoading(true); setError('')
    try {
      const page = await api.kyc({ tenant_id: appliedTenant, status: 1, cursor, limit: 20 }, controller.signal)
      if (controller.signal.aborted) return
      setItems((current) => append ? [...current, ...page.items] : page.items)
      setNext(page.next_cursor)
    } catch (cause) { if (!controller.signal.aborted) setError(errorMessage(cause)) } finally { if (!controller.signal.aborted) setLoading(false) }
  }, [appliedTenant])
  useEffect(() => { setItems([]); setNext(''); void load(); return () => controllerRef.current?.abort() }, [load])
  useEffect(() => () => { if (preview) URL.revokeObjectURL(preview.url) }, [preview])

  async function viewDocument(id: string, kind: 'front' | 'back' | 'selfie') {
    setError('')
    try {
      const blob = await api.kycDocument(id, kind, appliedTenant)
      setPreview((current) => {
        if (current) URL.revokeObjectURL(current.url)
        return { url: URL.createObjectURL(blob), kind }
      })
    } catch (cause) { setError(errorMessage(cause)) }
  }

  async function confirm() {
    if (!action) return
    if (action.type === 'reject' && !code.trim()) { setError('拒绝码不能为空'); return }
    setBusy(true); setError('')
    try {
      if (action.type === 'approve') await api.approveKyc(action.item.id)
      else await api.rejectKyc(action.item.id, { code: code.trim(), note })
      setNotice(`KYC ${action.item.id} 已${action.type === 'approve' ? '通过' : '拒绝'}`)
      setAction(undefined); await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  return <><PageHeader title="KYC 审核" subtitle="身份资料审核 · 跨租户命中风险提示 · 拒绝必须填写原因码" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); const nextTenant = tenant.trim(); if (!nextTenant) { setError('租户 ID 不能为空'); return }; if (nextTenant === appliedTenant) void load(); else setAppliedTenant(nextTenant) }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} required /></label><button className="button primary">查询</button></form>
      <StateBlock loading={loading && !items.length} error="" empty={!items.length}><div className="card-list">{items.map((item) => <article className="record-card kyc-card" key={item.id}><div><div className="title-line"><code>{item.id}</code>{item.cross_tenant_hit && <span className="risk-badge">跨租户命中</span>}</div><p className="muted">{item.user_id} · {formatDate(item.created_at)}</p><p>{item.doc_type} · Level {item.level}</p></div><div className="record-actions"><button className="button secondary small" onClick={() => void viewDocument(item.id, 'front')}>正面</button><button className="button secondary small" onClick={() => void viewDocument(item.id, 'back')}>反面</button><button className="button secondary small" onClick={() => void viewDocument(item.id, 'selfie')}>自拍</button><button className="button primary" aria-label={`通过 ${item.id}`} onClick={() => setAction({ type: 'approve', item })}>通过</button><button className="button danger-outline" aria-label={`拒绝 ${item.id}`} onClick={() => setAction({ type: 'reject', item })}>拒绝</button></div></article>)}</div></StateBlock><Pagination next={next} loading={loading} onLoad={() => void load(next, true)} /></section>
    {preview && <section className="panel"><div className="panel-head"><h2>证件预览 · {preview.kind}</h2><button className="button ghost" onClick={() => setPreview(undefined)}>关闭</button></div><img src={preview.url} alt={`KYC ${preview.kind}`} style={{ maxWidth: '100%', maxHeight: 480 }} /></section>}
    {action && <ConfirmDialog title={action.type === 'approve' ? '确认通过 KYC？' : '确认拒绝 KYC？'} description={action.type === 'approve' ? '通过后用户将获得相应身份认证等级。' : '拒绝结果将通知用户，请填写可追溯的原因。'} confirmLabel={action.type === 'approve' ? '确认通过' : '确认拒绝'} danger={action.type === 'reject'} busy={busy} onConfirm={() => void confirm()} onCancel={() => setAction(undefined)}>
      {action.type === 'reject' && <div className="form-stack"><label>拒绝码<input value={code} onChange={(event) => setCode(event.target.value)} required /></label><label>备注<textarea value={note} onChange={(event) => setNote(event.target.value)} placeholder="补充审核说明" /></label></div>}
    </ConfirmDialog>}
  </>
}
