import { beforeEach, describe, expect, it } from 'vitest'
import { MAX_TRACKED_BETS, useBetResults } from './resultStore'

const base = {
  tableName: '极速百家乐 01',
  market: 'banker' as const,
  odds: '1.95',
  stakeMinor: 1_000,
  currency: 'CNY' as const,
}

describe('resultStore（注单结果跟踪）', () => {
  beforeEach(() => {
    useBetResults.getState().clearTracked()
  })

  it('默认无跟踪项；track 后进入 tracking 状态', () => {
    expect(useBetResults.getState().tracked).toHaveLength(0)
    useBetResults.getState().track({ ...base, betId: 'b1' })
    const item = useBetResults.getState().tracked[0]
    expect(item?.betId).toBe('b1')
    expect(item?.status).toBe('tracking')
    expect(item?.market).toBe('banker')
  })

  it('同一注单重复 track 不产生重复项', () => {
    useBetResults.getState().track({ ...base, betId: 'b1' })
    useBetResults.getState().track({ ...base, betId: 'b1' })
    expect(useBetResults.getState().tracked).toHaveLength(1)
  })

  it('超过上限时丢弃最旧的跟踪项', () => {
    for (let index = 0; index < MAX_TRACKED_BETS + 2; index += 1) {
      useBetResults.getState().track({ ...base, betId: `b${index}` })
    }
    const ids = useBetResults.getState().tracked.map((item) => item.betId)
    expect(ids).toHaveLength(MAX_TRACKED_BETS)
    expect(ids).not.toContain('b0')
    expect(ids).not.toContain('b1')
  })

  it('updateTracked 更新状态与派彩', () => {
    useBetResults.getState().track({ ...base, betId: 'b1' })
    useBetResults.getState().updateTracked('b1', { status: 'won', payoutMinor: 1_950 })
    const item = useBetResults.getState().tracked[0]
    expect(item?.status).toBe('won')
    expect(item?.payoutMinor).toBe(1_950)
  })

  it('removeTracked / clearTracked 移除跟踪项', () => {
    useBetResults.getState().track({ ...base, betId: 'b1' })
    useBetResults.getState().track({ ...base, betId: 'b2' })
    useBetResults.getState().removeTracked('b1')
    expect(useBetResults.getState().tracked.map((item) => item.betId)).toEqual(['b2'])
    useBetResults.getState().clearTracked()
    expect(useBetResults.getState().tracked).toHaveLength(0)
  })
})
