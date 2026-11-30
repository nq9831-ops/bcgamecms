import { describe, expect, it } from 'vitest'
import { enUS } from './locales/en-US'
import { zhCN } from './locales/zh-CN'
import { SUPPORTED_LOCALES, t } from './index'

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

// RG 时长限额文案必须中性：只陈述已达上限与操作失败，不邀请返回或继续。
describe('责任博彩时长限额错误文案中性（非诱导）', () => {
  const DURATION_LIMIT_KEYS = ['responsible.error.sessionLimit', 'responsible.error.dailyDurationLimit']
  const INVITATION_WORDS = /明日|明天|再来|回来|继续|come back|continue|tomorrow|resume|return/i

  it.each(SUPPORTED_LOCALES)('%s：不含邀请返回/继续的措辞', (lng) => {
    for (const key of DURATION_LIMIT_KEYS) {
      const copy = t(key, { lng })
      expect(copy, `${lng}: ${key}`).not.toBe(key)
      expect(copy.trim(), `${lng}: ${key}`).not.toBe('')
      expect(copy, `${lng}: ${key}`).not.toMatch(INVITATION_WORDS)
      // 中性化后仍须说明「已达时长上限」，不能丢失信息
      expect(copy, `${lng}: ${key}`).toMatch(/上限|limit/i)
    }
  })
})
