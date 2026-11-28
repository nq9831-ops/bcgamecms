import { describe, expect, it } from 'vitest'
import { formatDate, formatDateTime, formatShortDateTime } from './format'

// 本地时区时间格式化（服务端只存 UTC，展示由客户端处理，09 §1）。
describe('time/format', () => {
  const at = new Date(2026, 10, 28, 9, 5, 3).getTime()

  it('formatDate → YYYY-MM-DD', () => {
    expect(formatDate(at)).toBe('2026-11-28')
  })

  it('formatDateTime → YYYY-MM-DD HH:mm（可选秒）', () => {
    expect(formatDateTime(at)).toBe('2026-11-28 09:05')
    expect(formatDateTime(at, { seconds: true })).toBe('2026-11-28 09:05:03')
  })

  it('formatShortDateTime → MM-DD HH:mm（列表行）', () => {
    expect(formatShortDateTime(at)).toBe('11-28 09:05')
  })
})
