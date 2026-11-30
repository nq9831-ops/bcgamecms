/* oxlint-disable react/only-export-components -- ToastProvider 与 useToast 按约定同文件提供 */
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'

export type ToastType = 'success' | 'error' | 'info'

export type ToastOptions = {
  message: string
  type?: ToastType
}

type ToastItem = ToastOptions & { id: number }

type ToastContextValue = {
  show: (options: ToastOptions) => void
}

const ToastContext = createContext<ToastContextValue | null>(null)

const typeDotClass: Record<ToastType, string> = {
  success: 'bg-success',
  error: 'bg-danger',
  info: 'bg-info',
}

/**
 * 顶部下拉横幅。同一时间只保留最新一条，3s 后自动消失。
 * 常驻 aria-live 区域保证读屏播报，横幅本身不拦截点击。
 */
export function ToastProvider({ children }: { children: ReactNode }) {
  const [toast, setToast] = useState<ToastItem | null>(null)
  const nextIdRef = useRef(0)

  const show = useCallback((options: ToastOptions) => {
    nextIdRef.current += 1
    setToast({ ...options, id: nextIdRef.current })
  }, [])

  useEffect(() => {
    if (!toast) return
    const timer = window.setTimeout(() => setToast(null), 3000)
    return () => window.clearTimeout(timer)
  }, [toast])

  const contextValue = useMemo(() => ({ show }), [show])

  return (
    <ToastContext.Provider value={contextValue}>
      {children}
      {typeof document === 'undefined'
        ? null
        : createPortal(
            <div className="pointer-events-none fixed inset-x-0 top-0 z-[400] flex justify-center px-4 pt-[max(12px,env(safe-area-inset-top))]">
              <div className="flex w-full max-w-md flex-col items-center">
                {toast ? (
                  <div
                    key={toast.id}
                    role={toast.type === 'error' ? 'alert' : 'status'}
                    aria-live={toast.type === 'error' ? 'assertive' : 'polite'}
                    aria-atomic="true"
                    className="flex w-full items-start gap-2.5 rounded-card border border-separator bg-surface-2/80 px-4 py-2.5 backdrop-blur-[20px] backdrop-saturate-150 transition-[opacity,transform] duration-200 ease-out starting:-translate-y-2 starting:opacity-0 motion-reduce:transition-none motion-reduce:starting:translate-y-0"
                  >
                    <span
                      aria-hidden="true"
                      className={`mt-[7px] h-2 w-2 shrink-0 rounded-pill ${typeDotClass[toast.type ?? 'info']}`}
                    />
                    <span className="line-clamp-2 min-w-0 flex-1 break-words text-[15px] leading-[20px] text-ink">
                      {toast.message}
                    </span>
                  </div>
                ) : null}
              </div>
            </div>,
            document.body,
          )}
    </ToastContext.Provider>
  )
}

export function useToast(): ToastContextValue {
  const context = useContext(ToastContext)
  if (!context) throw new Error('useToast must be used within ToastProvider')
  return context
}
