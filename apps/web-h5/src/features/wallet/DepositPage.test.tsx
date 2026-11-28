import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import DepositPage from './DepositPage'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

async function submitDeposit() {
  renderWithProviders(<DepositPage />, { route: '/wallet/deposit' })

  const input = await screen.findByLabelText(t('wallet.deposit.amountLabel'))
  fireEvent.change(input, { target: { value: '500' } })
  fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.next') }))

  const channel = await screen.findByRole('radio', { name: /银行卡快捷/ })
  fireEvent.click(channel)
  fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.submit') }))

  const orderId = await screen.findByText(/^DEP-\d{8}-\d{4}$/)
  expect(orderId).toBeInTheDocument()
  expect(screen.getByText(t('wallet.deposit.pending.title'))).toBeInTheDocument()
  return orderId.textContent!
}

describe('DepositPage', () => {
  it('金额 → 通道 → 提交后进入等待支付并显示订单号', async () => {
    const orderId = await submitDeposit()

    expect(screen.getByText(orderId)).toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.success.title'))).not.toBeInTheDocument()
  })

  it('只有确认支付成功后才展示成功和确认接口返回的余额', async () => {
    let resolveConfirmation!: (result: Awaited<ReturnType<typeof api.wallet.confirmDepositOrder>>) => void
    const confirmation = new Promise<Awaited<ReturnType<typeof api.wallet.confirmDepositOrder>>>(
      (resolve) => {
        resolveConfirmation = resolve
      },
    )
    vi.spyOn(api.wallet, 'confirmDepositOrder').mockReturnValueOnce(confirmation)

    await submitDeposit()
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.pending.paid') }))

    expect(screen.getByText(t('wallet.deposit.pending.title'))).toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.success.title'))).not.toBeInTheDocument()

    resolveConfirmation({ ok: true, status: 'paid', balanceAfterMinor: 999_999 })

    expect(await screen.findByText(t('wallet.deposit.success.title'))).toBeInTheDocument()
    expect(screen.getByText('¥9,999.99')).toBeInTheDocument()
    expect(screen.queryByText('¥1,623.56')).not.toBeInTheDocument()
  })

  it('确认仍为 pending 时保持等待支付', async () => {
    vi.spyOn(api.wallet, 'confirmDepositOrder').mockResolvedValueOnce({
      ok: true,
      status: 'pending',
    })

    const orderId = await submitDeposit()
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.pending.paid') }))

    await vi.waitFor(() => {
      expect(api.wallet.confirmDepositOrder).toHaveBeenCalledWith(orderId)
    })
    expect(screen.getByText(t('wallet.deposit.pending.title'))).toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.success.title'))).not.toBeInTheDocument()
  })

  it('模拟支付使用真实确认接口的余额', async () => {
    const before = await api.wallet.getSummary()
    await submitDeposit()
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.pending.paid') }))

    expect(await screen.findByText(t('wallet.deposit.success.title'))).toBeInTheDocument()
    expect(
      screen.getByText(formatMoney(before.availableMinor + 50_000, 'CNY')),
    ).toBeInTheDocument()
  })
})
