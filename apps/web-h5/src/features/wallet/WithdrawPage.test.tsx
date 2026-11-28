import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import WithdrawPage from './WithdrawPage'

afterEach(cleanup)

describe('WithdrawPage', () => {
  it('金额超过可用余额时显示行内错误', async () => {
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const input = await screen.findByLabelText(t('wallet.withdraw.amountLabel'))
    expect(
      screen.getByText(
        t('wallet.withdraw.available', { amount: formatMoney(123_456, 'CNY') }),
      ),
    ).toBeInTheDocument()

    fireEvent.change(input, { target: { value: '2000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByText(t('wallet.withdraw.error.insufficient'))).toBeInTheDocument()
  })
})
