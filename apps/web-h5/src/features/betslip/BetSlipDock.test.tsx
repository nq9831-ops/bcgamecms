import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import type { PlaceBetResult } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import { BetSlipDock } from './BetSlipDock'
import { useBetResults } from './resultStore'
import { useBetSlip } from './store'

const SELECTION = {
  id: 'baccarat-01:banker',
  market: 'banker' as const,
  odds: '1.95',
  stakeMinor: 1_000,
  tableId: 'baccarat-01',
  tableName: '极速百家乐 01',
  roundId: 'R-20261128-0891',
  currency: 'CNY' as const,
  limitMaxMinor: 5_000_000,
}

describe('BetSlipDock（注单确认）', () => {
  beforeEach(() => {
    useBetSlip.getState().clear()
    useBetSlip.getState().setLocked(false)
    useBetSlip.getState().add({ ...SELECTION })
    useBetResults.getState().clearTracked()
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('部分失败仅保留失败及未提交项，重试复用幂等键且不重复已接受注单', async () => {
    useBetSlip.getState().clear()
    for (const [index, market] of (['banker', 'player', 'tie'] as const).entries()) {
      useBetSlip.getState().add({
        ...SELECTION,
        id: `baccarat-01:${market}`,
        market,
        idempotencyKey: `key-${market}`,
        stakeMinor: 1_000 + index,
      })
    }
    const original = useBetSlip.getState().selections
    let resolveFirst!: (result: PlaceBetResult) => void
    const first = new Promise<PlaceBetResult>((resolve) => {
      resolveFirst = resolve
    })
    const placeBet = vi
      .spyOn(api.game, 'placeBet')
      .mockImplementationOnce(() => first)
      .mockResolvedValueOnce({ ok: false, message: 'bet.error.submit' })
      .mockResolvedValue({ ok: true, betId: 'B-retry', status: 'pending' })

    renderWithProviders(<BetSlipDock />, { route: '/table/baccarat-01' })
    fireEvent.click(screen.getByRole('button', { name: t('bet.confirmAction') }))
    fireEvent.click(
      screen.getByRole('button', {
        name: t('bet.confirm', { amount: formatMoney(3_003, 'CNY') }),
      }),
    )

    expect(placeBet).toHaveBeenCalledTimes(1)
    expect(placeBet.mock.calls[0]?.[0].idempotencyKey).toBe('key-banker')
    expect(screen.getByRole('textbox', { name: `${t('bet.stake')} ${t('bet.banker')}` })).toBeDisabled()
    expect(screen.getByRole('button', { name: `${t('bet.remove')} ${t('bet.banker')}` })).toBeDisabled()

    await act(async () => {
      resolveFirst({ ok: true, betId: 'B-1', status: 'pending' })
      await first
    })

    await screen.findByText(t('bet.error.submit'))
    expect(placeBet).toHaveBeenCalledTimes(2)
    expect(useBetSlip.getState().selections.map((item) => item.id)).toEqual([
      'baccarat-01:player',
      'baccarat-01:tie',
    ])

    fireEvent.click(
      await screen.findByRole('button', {
        name: t('bet.confirm', { amount: formatMoney(2_003, 'CNY') }),
      }),
    )

    await waitFor(() => expect(useBetSlip.getState().selections).toHaveLength(0))
    expect(placeBet.mock.calls.map(([input]) => input.idempotencyKey)).toEqual([
      'key-banker',
      'key-player',
      'key-player',
      'key-tie',
    ])
    expect(placeBet.mock.calls[2]?.[0]).toMatchObject({ stakeMinor: 1_001 })
    expect(placeBet.mock.calls[3]?.[0]).toMatchObject({ stakeMinor: 1_002 })
    expect(original[1]?.idempotencyKey).toBe(placeBet.mock.calls[2]?.[0].idempotencyKey)
  })

  it('打开 Sheet 并确认投注成功后清空注单', async () => {
    renderWithProviders(<BetSlipDock />, { route: '/table/baccarat-01' })

    fireEvent.click(screen.getByRole('button', { name: t('bet.confirmAction') }))

    const dialog = await screen.findByRole('dialog', { name: t('bet.sheetTitle') })
    expect(dialog).toBeInTheDocument()
    expect(screen.getByText(t('bet.total'))).toBeInTheDocument()

    const confirmButton = screen.getByRole('button', {
      name: t('bet.confirm', { amount: formatMoney(1_000, 'CNY') }),
    })
    fireEvent.click(confirmButton)

    await waitFor(() => {
      expect(useBetSlip.getState().selections).toHaveLength(0)
    })
    expect(await screen.findByText(t('bet.success'))).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('提交成功后展示注单结果跟踪（结算中）', async () => {
    // 轮询挂起：只验证跟踪层出现与其 pending 展示，不变动台账。
    vi.spyOn(api.records, 'getBet').mockReturnValue(new Promise<never>(() => {}))

    renderWithProviders(<BetSlipDock />, { route: '/table/baccarat-01' })

    fireEvent.click(screen.getByRole('button', { name: t('bet.confirmAction') }))
    fireEvent.click(
      await screen.findByRole('button', {
        name: t('bet.confirm', { amount: formatMoney(1_000, 'CNY') }),
      }),
    )

    await waitFor(() => {
      expect(useBetSlip.getState().selections).toHaveLength(0)
    })
    expect(useBetResults.getState().tracked).toHaveLength(1)
    expect(screen.getByTestId('bet-result-tracker')).toBeInTheDocument()
    expect(screen.getByText(t('bet.result.pending'))).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('bet.result.dismiss') }))
    expect(screen.queryByTestId('bet-result-tracker')).not.toBeInTheDocument()
  })
})
