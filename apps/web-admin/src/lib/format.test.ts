import { describe, expect, it } from 'vitest'
import { formatDate, formatMoney } from './format'

describe('operational formatting', () => {
  it('formats minor money using currency scale', () => {
    expect(formatMoney(123456, 'USD')).toContain('1,234.56')
    expect(formatMoney(1_234_560_000, 'USDT')).toContain('1,234.560000 USDT')
    expect(formatMoney(1_234_560_000, 'USDT')).not.toContain('123,456')
    expect(formatMoney(100_000_000, 'ETH')).toContain('1.00000000 ETH')
    expect(formatMoney(1234, 'JPY')).toContain('1,234')
    expect(formatMoney(1000, 'KWD')).toContain('1.000')
  })

  it('formats UTC timestamps in local timezone', () => {
    const rendered = formatDate('2026-11-29T06:30:00Z')
    expect(rendered).not.toBe('2026-11-29T06:30:00Z')
    expect(new Date(rendered).getTime()).toBe(new Date('2026-11-29T06:30:00Z').getTime())
  })
})
