// 游标分页的 mock 实现：cursor 为不透明字符串（此处编码 offset），
// 与 09 §1「游标分页」语义一致，页面不解析 cursor。

export const DEFAULT_PAGE_SIZE = 20
export const MAX_PAGE_SIZE = 100

export type PageSlice<T> = {
  items: T[]
  nextCursor: string | null
  hasMore: boolean
}

export function parseCursor(cursor: string | null | undefined): number {
  if (!cursor) return 0
  const parsed = Number.parseInt(cursor, 10)
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0
}

export function clampLimit(limit: number | undefined): number {
  if (limit === undefined || !Number.isFinite(limit)) return DEFAULT_PAGE_SIZE
  return Math.min(MAX_PAGE_SIZE, Math.max(1, Math.floor(limit)))
}

/** 对已排好序的全量行做一次游标切片。 */
export function slicePage<T>(
  rows: T[],
  params: { cursor?: string | null; limit?: number },
): PageSlice<T> {
  const offset = parseCursor(params.cursor)
  const limit = clampLimit(params.limit)
  const items = rows.slice(offset, offset + limit)
  const nextOffset = offset + items.length
  const hasMore = nextOffset < rows.length
  return {
    items,
    nextCursor: hasMore ? String(nextOffset) : null,
    hasMore,
  }
}
