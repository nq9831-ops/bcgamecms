import { afterEach, describe, expect, it, vi } from 'vitest'
import type { BetRecord } from '../../lib/api'
import { pollBetResult } from './pollBetResult'

// 注单结果轮询：pending → settled / 超时 / 中止 / 查无此单。
// 用假定时器验证间隔、超时上限与定时器清理。

function bet(status: BetRecord['status']): BetRecord {
  return {
    id: 'B-1',
    tableId: 'baccarat-01',
    tableName: '极速百家乐 01',
    gameName: '极速百家乐',
    roundId: 'R-1',
    market: 'banker',
    odds: '1.95',
    stakeMinor: 1_000,
    payoutMinor: status === 'won' ? 1_950 : 0,
    currency: 'CNY',
    status,
    createdAtMs: Date.now(),
    settledAtMs: status === 'pending' ? null : Date.now(),
  }
}

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('pollBetResult', () => {
  it('pending 后按间隔轮询直到 settled，并清理定时器', async () => {
    vi.useFakeTimers()
    const getBet = vi
      .fn()
      .mockResolvedValueOnce(bet('pending'))
      .mockResolvedValueOnce(bet('won'))

    const pending = pollBetResult({ betId: 'B-1', getBet, intervalMs: 1_000, timeoutMs: 5_000 })
    await vi.advanceTimersByTimeAsync(0)
    expect(getBet).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(1_000)
    await expect(pending).resolves.toMatchObject({ status: 'settled', bet: { status: 'won' } })
    expect(getBet).toHaveBeenCalledTimes(2)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('超过时间上限返回 timeout，不再继续轮询', async () => {
    vi.useFakeTimers()
    const getBet = vi.fn().mockResolvedValue(bet('pending'))

    const pending = pollBetResult({ betId: 'B-1', getBet, intervalMs: 1_000, timeoutMs: 2_500 })
    await vi.advanceTimersByTimeAsync(5_000)
    await expect(pending).resolves.toEqual({ status: 'timeout' })
    expect(getBet).toHaveBeenCalledTimes(3)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('查无此单立即返回 not_found', async () => {
    vi.useFakeTimers()
    const pending = pollBetResult({
      betId: 'B-x',
      getBet: vi.fn().mockResolvedValue(null),
      intervalMs: 1_000,
      timeoutMs: 5_000,
    })
    await vi.advanceTimersByTimeAsync(0)
    await expect(pending).resolves.toEqual({ status: 'not_found' })
    expect(vi.getTimerCount()).toBe(0)
  })

  it('AbortSignal 中止后返回 aborted 且清理定时器', async () => {
    vi.useFakeTimers()
    const controller = new AbortController()
    const getBet = vi.fn().mockResolvedValue(bet('pending'))

    const pending = pollBetResult({
      betId: 'B-1',
      getBet,
      intervalMs: 1_000,
      timeoutMs: 5_000,
      signal: controller.signal,
    })
    await vi.advanceTimersByTimeAsync(0)
    controller.abort()
    await expect(pending).resolves.toEqual({ status: 'aborted' })
    expect(vi.getTimerCount()).toBe(0)

    // 中止后不会再发起新请求
    const calls = getBet.mock.calls.length
    await vi.advanceTimersByTimeAsync(5_000)
    expect(getBet).toHaveBeenCalledTimes(calls)
  })

  it('单次请求失败不终止，下一轮成功即结算', async () => {
    vi.useFakeTimers()
    const getBet = vi
      .fn()
      .mockRejectedValueOnce(new Error('network'))
      .mockResolvedValueOnce(bet('lost'))

    const pending = pollBetResult({ betId: 'B-1', getBet, intervalMs: 1_000, timeoutMs: 5_000 })
    await vi.advanceTimersByTimeAsync(1_000)
    await expect(pending).resolves.toMatchObject({ status: 'settled', bet: { status: 'lost' } })
    expect(vi.getTimerCount()).toBe(0)
  })

  it('settled 状态（void）也视为终态', async () => {
    vi.useFakeTimers()
    const pending = pollBetResult({
      betId: 'B-1',
      getBet: vi.fn().mockResolvedValue(bet('void')),
      intervalMs: 1_000,
      timeoutMs: 5_000,
    })
    await vi.advanceTimersByTimeAsync(0)
    await expect(pending).resolves.toMatchObject({ status: 'settled', bet: { status: 'void' } })
  })
})
