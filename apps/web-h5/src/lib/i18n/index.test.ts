import { describe, expect, it } from 'vitest'
import { enUS } from './locales/en-US'
import { zhCN } from './locales/zh-CN'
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

  it('命名空间拆分后导航与页面标题可用', () => {
    expect(t('nav.lobby')).toBe('大厅')
    expect(t('page.table')).toBe('真人桌台')
    expect(t('wallet.title')).toBe('钱包')
    expect(t('agent.title')).toBe('代理中心')
  })

  it('zh-CN 与 en-US key 严格一致', () => {
    expect(Object.keys(enUS).sort()).toEqual(Object.keys(zhCN).sort())
  })
})
