import { useEffect, useRef, type ReactNode } from 'react'

export function ConfirmDialog({ title, description, confirmLabel, danger = false, busy = false, onConfirm, onCancel, children }: { title: string; description: string; confirmLabel: string; danger?: boolean; busy?: boolean; onConfirm: () => void; onCancel: () => void; children?: ReactNode }) {
  const cancelRef = useRef<HTMLButtonElement>(null)
  useEffect(() => { cancelRef.current?.focus() }, [])
  return <div className="modal-backdrop" onMouseDown={(event) => { if (event.target === event.currentTarget && !busy) onCancel() }}>
    <section className="modal" role="dialog" aria-modal="true" aria-labelledby="confirm-title">
      <div className={`confirm-icon ${danger ? 'danger' : ''}`}>!</div>
      <h2 id="confirm-title">{title}</h2>
      <p className="muted">{description}</p>
      {children}
      <div className="modal-actions">
        <button ref={cancelRef} className="button secondary" onClick={onCancel} disabled={busy}>取消</button>
        <button className={`button ${danger ? 'danger' : 'primary'}`} onClick={onConfirm} disabled={busy}>{busy ? '处理中…' : confirmLabel}</button>
      </div>
    </section>
  </div>
}
