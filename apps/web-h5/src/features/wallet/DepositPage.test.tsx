import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import DepositPage from './DepositPage'

afterEach(cleanup)

describe('DepositPage', () => {
  it('金额 → 通道 → 提交后进入等待支付并显示订单号', async () => {
    renderWithProviders(<DepositPage />, { route: '/wallet/deposit' })

    const input = await screen.findByLabelText(t('wallet.deposit.amountLabel'))
    fireEvent.change(input, { target: { value: '500' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.next') }))

    const channel = await screen.findByRole('radio', { name: /银行卡快捷/ })
    fireEvent.click(channel)
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.submit') }))

    expect(await screen.findByText('DEP-20261128-0001')).toBeInTheDocument()
    expect(screen.getByText(t('wallet.deposit.pending.title'))).toBeInTheDocument()
  })
})
