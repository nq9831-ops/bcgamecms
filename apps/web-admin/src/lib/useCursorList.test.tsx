import { act, renderHook, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { Page } from './types'
import { useCursorList } from './useCursorList'

type Row = { id: string }

function page(items: Row[], next = ''): Page<Row> {
  return { items, next_cursor: next }
}

describe('useCursorList', () => {
  it('首次加载后追加下一页并保留前序数据', async () => {
    const fetchPage = vi
      .fn<(cursor: string, signal: AbortSignal) => Promise<Page<Row>>>()
      .mockResolvedValueOnce(page([{ id: 'a' }], 'c1'))
      .mockResolvedValueOnce(page([{ id: 'b' }]))

    const { result } = renderHook(() => useCursorList(fetchPage))

    await waitFor(() => expect(result.current.items).toEqual([{ id: 'a' }]))
    expect(result.current.next).toBe('c1')

    await act(async () => {
      await result.current.load('c1', true)
    })
    expect(result.current.items).toEqual([{ id: 'a' }, { id: 'b' }])
    expect(result.current.next).toBe('')
    expect(result.current.loading).toBe(false)
  })

  it('加载失败时记录错误并结束 loading', async () => {
    const fetchPage = vi
      .fn<(cursor: string, signal: AbortSignal) => Promise<Page<Row>>>()
      .mockRejectedValue(new Error('boom'))

    const { result } = renderHook(() => useCursorList(fetchPage))

    await waitFor(() => expect(result.current.error).toBe('boom'))
    expect(result.current.loading).toBe(false)
  })
})
