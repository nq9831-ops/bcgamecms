import type { ReactNode } from 'react'

export function PageHeader({ title, subtitle, actions }: { title: string; subtitle?: string; actions?: ReactNode }) {
  return <header className="page-header"><div><p className="eyebrow">OPERATIONS / W17</p><h1>{title}</h1>{subtitle && <p className="muted">{subtitle}</p>}</div>{actions && <div className="header-actions">{actions}</div>}</header>
}

export function StateBlock({ loading = false, error, empty, emptyText = '暂无数据', children }: { loading?: boolean; error?: string; empty?: boolean; emptyText?: string; children: ReactNode }) {
  if (loading) return <div className="state" role="status"><span className="spinner" />正在加载数据…</div>
  if (error) return <div className="state error" role="alert"><strong>加载失败</strong><span>{error}</span></div>
  if (empty) return <div className="state empty"><span className="empty-mark">◇</span><strong>没有符合条件的记录</strong><span>{emptyText}</span></div>
  return <>{children}</>
}

export function Pagination({ next, loading, onLoad }: { next: string; loading: boolean; onLoad: () => void }) {
  if (!next) return null
  return <div className="pagination"><button className="button secondary" onClick={onLoad} disabled={loading}>{loading ? '加载中…' : '加载更多'}</button></div>
}

export function Notice({ children, tone = 'success' }: { children: ReactNode; tone?: 'success' | 'danger' | 'info' }) {
  return <div className={`notice ${tone}`} role={tone === 'danger' ? 'alert' : 'status'}>{children}</div>
}
