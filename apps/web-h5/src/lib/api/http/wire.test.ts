import { describe, expect, it } from 'vitest'
import { fromWireMoney, fromWireTime, toWireMoney } from './wire'

describe('H5 wire adapters reuse shared contract validation', () => {
  it('保留 legacy BTC 的 8 位最小单位语义', () => {
    expect(toWireMoney(100_000_000, 'BTC')).toEqual({ amount_minor: 100_000_000, currency: 'BTC' })
    expect(fromWireMoney({ amount_minor: 100_000_000, currency: 'BTC' })).toEqual({
      amountMinor: 100_000_000,
      currency: 'BTC',
    })
    expect(fromWireMoney(null, 'BTC')).toEqual({ amountMinor: 0, currency: 'BTC' })
  })

  it('拒绝不安全的金额最小单位', () => {
    expect(() => toWireMoney(1.5, 'CNY')).toThrow(/safe integer/i)
    expect(() => fromWireMoney({ amount_minor: Number.MAX_SAFE_INTEGER + 1, currency: 'CNY' })).toThrow(/safe integer/i)
  })

  it('时间解析复用共享 RFC3339 校验并拒绝不可能的日期', () => {
    expect(fromWireTime('2024-02-29T23:59:59.123456789+08:00')).toBe(Date.parse('2024-02-29T15:59:59.123Z'))
    expect(fromWireTime('2026-02-30T00:00:00Z')).toBeNull()
    expect(fromWireTime(null)).toBeNull()
  })
})
