import { useCallback, useEffect, useRef, useState } from 'react'
import { errorMessage } from './api'
import type { Page } from './types'

type CursorLoader<T> = (cursor: string, signal: AbortSignal) => Promise<Page<T>>

/**
 * Admin 列表页统一的游标分页状态：切换查询条件时重置，
 * 加载时中止上一个请求，追加页保留已加载项。
 */
export function useCursorList<T>(
  fetchPage: CursorLoader<T>,
  options: { initialLoading?: boolean } = {},
) {
  const [items, setItems] = useState<T[]>([])
  const [next, setNext] = useState('')
  const [loading, setLoading] = useState(options.initialLoading ?? false)
  const [error, setError] = useState('')
  const controllerRef = useRef<AbortController | null>(null)

  const load = useCallback(
    async (cursor = '', append = false) => {
      controllerRef.current?.abort()
      const controller = new AbortController()
      controllerRef.current = controller
      setLoading(true)
      setError('')
      try {
        const page = await fetchPage(cursor, controller.signal)
        if (controller.signal.aborted) return
        setItems((current) => (append ? [...current, ...page.items] : page.items))
        setNext(page.next_cursor)
      } catch (cause) {
        if (!controller.signal.aborted) setError(errorMessage(cause))
      } finally {
        if (!controller.signal.aborted) setLoading(false)
      }
    },
    [fetchPage],
  )

  useEffect(() => {
    // oxlint-disable-next-line react/set-state-in-effect -- 首次加载需要先清空上一查询的游标结果
    setItems([])
    setNext('')
    void load()
    return () => controllerRef.current?.abort()
  }, [load])

  return { items, next, loading, error, setError, load }
}
