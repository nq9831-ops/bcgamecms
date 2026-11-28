import { useEffect, useRef } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'

export type SheetProps = {
  open: boolean
  onClose: () => void
  title?: string
  children: ReactNode
  footer?: ReactNode
  full?: boolean
}

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'area[href]',
  'button',
  'input',
  'select',
  'textarea',
  'iframe',
  '[contenteditable="true"]',
  '[tabindex]',
].join(',')

function getFocusableElements(panel: HTMLElement): HTMLElement[] {
  return Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (element) =>
      element.tabIndex >= 0 &&
      !element.matches(':disabled') &&
      !element.closest('[hidden], [inert], [aria-hidden="true"]'),
  )
}

/**
 * 底部弹出面板（iOS Sheet 观感）。
 * - 遮罩点击 / Esc 关闭；打开时聚焦面板，关闭时还原焦点。
 * - Tab 焦点限制在面板内，打开期间 app root 为 inert。
 * - 280ms 位移过渡，prefers-reduced-motion 下直接呈现。
 */
export function Sheet({ open, onClose, title, children, footer, full = false }: SheetProps) {
  const panelRef = useRef<HTMLDivElement>(null)
  const restoreFocusRef = useRef<HTMLElement | null>(null)
  const onCloseRef = useRef(onClose)

  useEffect(() => {
    onCloseRef.current = onClose
  }, [onClose])

  useEffect(() => {
    if (!open || typeof document === 'undefined') return
    const panel = panelRef.current
    if (!panel) return

    const active = document.activeElement
    restoreFocusRef.current = active instanceof HTMLElement ? active : null
    panel.focus()

    const root = document.getElementById('root')
    const wasInert = root?.hasAttribute('inert') ?? false
    if (root) root.setAttribute('inert', '')

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        onCloseRef.current()
        return
      }
      if (event.key !== 'Tab') return

      const focusable = getFocusableElements(panel)
      const first = focusable[0]
      const last = focusable[focusable.length - 1]
      if (!first || !last) {
        event.preventDefault()
        panel.focus()
        return
      }

      const current = document.activeElement
      if (!panel.contains(current) || current === panel) {
        event.preventDefault()
        const target = event.shiftKey ? last : first
        target.focus()
      } else if (event.shiftKey && current === first) {
        event.preventDefault()
        last.focus()
      } else if (!event.shiftKey && current === last) {
        event.preventDefault()
        first.focus()
      }
    }

    const handleFocusIn = (event: FocusEvent) => {
      if (!(event.target instanceof Node) || !panel.contains(event.target)) panel.focus()
    }

    document.addEventListener('keydown', handleKeyDown)
    document.addEventListener('focusin', handleFocusIn)
    return () => {
      document.removeEventListener('keydown', handleKeyDown)
      document.removeEventListener('focusin', handleFocusIn)
      if (root && !wasInert) root.removeAttribute('inert')
      restoreFocusRef.current?.focus()
      restoreFocusRef.current = null
    }
  }, [open])

  if (!open || typeof document === 'undefined') return null

  return createPortal(
    <>
      <div
        data-testid="sheet-backdrop"
        aria-hidden="true"
        onClick={onClose}
        className="fixed inset-0 z-[300] bg-black/40 transition-opacity duration-[280ms] ease-out starting:opacity-0 motion-reduce:transition-none"
      />
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        tabIndex={-1}
        className={`fixed inset-x-0 bottom-0 z-[300] mx-auto flex w-full max-w-lg flex-col overflow-hidden rounded-t-sheet border-t-[0.5px] border-separator bg-surface outline-none transition-transform duration-[280ms] ease-[cubic-bezier(0.32,0.72,0,1)] starting:translate-y-full motion-reduce:translate-y-0 motion-reduce:transition-none ${
          full ? 'h-[95dvh]' : 'max-h-[85dvh]'
        }`}
      >
        <div
          aria-hidden="true"
          className="mx-auto mt-2 h-[5px] w-9 shrink-0 rounded-pill bg-ink-3/30"
        />
        {title ? (
          <div className="flex min-h-11 items-center justify-center px-4 pt-1">
            <h2 className="text-center text-[17px] font-semibold text-ink">{title}</h2>
          </div>
        ) : (
          <div className="h-2 shrink-0" />
        )}
        <div
          className={`min-h-0 flex-1 overflow-y-auto px-4 pt-1 ${
            footer ? 'pb-4' : 'pb-[max(16px,env(safe-area-inset-bottom))]'
          }`}
        >
          {children}
        </div>
        {footer ? (
          <div className="shrink-0 border-t-[0.5px] border-separator px-4 pt-3 pb-[max(12px,env(safe-area-inset-bottom))]">
            {footer}
          </div>
        ) : null}
      </div>
    </>,
    document.body,
  )
}
