import { act, cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import type { BetRecord, BetStatus } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import { BetResultTracker } from './BetResultTracker'
import { useBetResults } from './resultStore'

function bet(status: BetStatus, payoutMinor = 0): BetRecord {
  return {
    id: 'bet-1',
    tableId: 'baccarat-01',
    tableName: '极速百家乐 01',
    gameName: '极速百家乐',
    roundId: 'R-20261128-0891',
    market: 'banker',
    odds: '1.95',
    stakeMinor: 1_000,
    payoutMinor,
    currency: 'CNY',
    status,
    createdAtMs: Date.UTC(2026, 10, 28, 4, 0, 0),
    settledAtMs: status === 'pending' ? null : Date.UTC(2026, 10, 28, 4, 0, 30),
  }
}

const TRACK_INPUT = {
  betId: 'bet-1',
  tableName: '极速百家乐 01',
  market: 'banker' as const,
  odds: '1.95',
  stakeMinor: 1_000,
  currency: 'CNY' as const,
}

describe('BetResultTracker（注单结果展示）', () => {
  beforeEach(() => {
    useBetResults.getState().clearTracked()
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('pending 时展示结算中，轮询到已结算后展示结果与派彩', async () => {
    vi.useFakeTimers()
    const getBet = vi
      .spyOn(api.records, 'getBet')
      .mockResolvedValueOnce(bet('pending'))
      .mockResolvedValueOnce(bet('won', 1_950))

    useBetResults.getState().track({ ...TRACK_INPUT })
    renderWithProviders(<BetResultTracker intervalMs={1_000} timeoutMs={10_000} />)

    expect(screen.getByTestId('bet-result-tracker')).toBeInTheDocument()
    expect(screen.getByText(t('bet.result.pending'))).toBeInTheDocument()

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_100)
    })

    expect(getBet).toHaveBeenCalledWith('bet-1')
    expect(screen.getByText(t('bet.result.won'))).toBeInTheDocument()
    expect(
      screen.getByText(t('bet.result.payout', { amount: formatMoney(1_950, 'CNY') }), {
        exact: false,
      }),
    ).toBeInTheDocument()
  })

  it('超时后展示结算超时提示', async () => {
    vi.useFakeTimers()
    vi.spyOn(api.records, 'getBet').mockResolvedValue(bet('pending'))

    useBetResults.getState().track({ ...TRACK_INPUT })
    renderWithProviders(<BetResultTracker intervalMs={1_000} timeoutMs={2_000} />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100)
    })

    expect(screen.getByText(t('bet.result.timeout'))).toBeInTheDocument()
  })

  it('请求返回 null 时展示注单不存在', async () => {
    vi.useFakeTimers()
    vi.spyOn(api.records, 'getBet').mockResolvedValue(null)

    useBetResults.getState().track({ ...TRACK_INPUT })
    renderWithProviders(<BetResultTracker intervalMs={1_000} timeoutMs={5_000} />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })

    expect(screen.getByText(t('bet.result.notFound'))).toBeInTheDocument()
  })

  it('关闭按钮移除跟踪项；无跟踪项时不渲染', () => {
    // 挂起的请求避免测试结束后异步更新（cleanup 会中止轮询）。
    vi.spyOn(api.records, 'getBet').mockReturnValue(new Promise(() => {}))
    useBetResults.getState().track({ ...TRACK_INPUT })
    renderWithProviders(<BetResultTracker />)

    fireEvent.click(screen.getByRole('button', { name: t('bet.result.dismiss') }))
    expect(screen.queryByTestId('bet-result-tracker')).not.toBeInTheDocument()
  })

  it('卸载时中止轮询，不再请求', async () => {
    vi.useFakeTimers()
    const getBet = vi.spyOn(api.records, 'getBet').mockResolvedValue(bet('pending'))

    useBetResults.getState().track({ ...TRACK_INPUT })
    const { unmount } = renderWithProviders(<BetResultTracker intervalMs={1_000} />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(getBet).toHaveBeenCalledTimes(1)

    unmount()
    await vi.advanceTimersByTimeAsync(5_000)
    expect(getBet).toHaveBeenCalledTimes(1)
  })
})
