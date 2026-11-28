import { describe, expect, it } from 'vitest'
import { formatMoney } from './formatMoney'

describe('formatMoney（金额格式化唯一入口，03 §9.3）', () => {
  it('法币：整数最小单位 → 带符号与千分位', () => {
    expect(formatMoney(123456, 'CNY')).toBe('¥1,234.56')
  })

  it('加密货币：数字 + 币种后缀', () => {
    expect(formatMoney(123456, 'USDT')).toBe('1,234.56 USDT')
  })

  it('零小数位币种（JPY）不带小数', () => {
    expect(formatMoney(123400, 'JPY')).toContain('123,400')
  })

  it('负数金额带负号', () => {
    expect(formatMoney(-5000, 'CNY')).toBe('-¥50.00')
  })
})
