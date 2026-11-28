import { fireEvent, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import { BetSlipDock } from './BetSlipDock'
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
})
