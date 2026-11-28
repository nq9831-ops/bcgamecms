import { describe, expect, it } from 'vitest'
import { t } from './index'

describe('i18n t()（ICU MessageFormat，03 §9.1）', () => {
  it('复数：count=0 → 暂无记录', () => {
    expect(t('records.count', { count: 0 })).toBe('暂无记录')
  })

  it('复数：count=5 → 共 5 条记录', () => {
    expect(t('records.count', { count: 5 })).toBe('共 5 条记录')
  })

  it('简单插值', () => {
    expect(t('bet.confirm', { amount: '¥200' })).toBe('确认投注 ¥200')
  })
})
