import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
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

  it('renders remote channel data and honors an already-paid order status', async () => {
    vi.spyOn(api.wallet, 'listDepositChannels').mockResolvedValueOnce([
      {
        id: 'remote-bank',
        name: 'Remote Bank Channel',
        method: 'bank',
        minMinor: 10_000,
        maxMinor: 5_000_000,
        feeBps: 0,
        etaMinutes: 3,
        currency: 'CNY',
      },
    ])
    vi.spyOn(api.wallet, 'createDepositOrder').mockResolvedValueOnce({
      ok: true,
      orderId: 'REMOTE-DEP-001',
      status: 'paid',
      balanceAfterMinor: 150_000,
    })
    renderWithProviders(<DepositPage />, { route: '/wallet/deposit' })

    fireEvent.change(screen.getByLabelText(t('wallet.deposit.amountLabel')), {
      target: { value: '500' },
    })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.next') }))

    const channel = await screen.findByRole('radio', { name: /Remote Bank Channel/ })
    fireEvent.click(channel)
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.submit') }))

    expect(await screen.findByText(t('wallet.deposit.success.title'))).toBeInTheDocument()
    expect(screen.getByText('¥1,500.00')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: t('wallet.deposit.pending.paid') })).not.toBeInTheDocument()
    expect(screen.getByText(t('wallet.deposit.success.remoteNote'))).toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.success.mockNote'))).not.toBeInTheDocument()
  })

  it('充值成功提示提供中英文远端支付说明且不含模拟文案', () => {
    for (const lng of ['zh-CN', 'en-US'] as const) {
      const remoteNote = t('wallet.deposit.success.remoteNote', { lng })
      expect(remoteNote).not.toBe('wallet.deposit.success.remoteNote')
      expect(remoteNote).not.toMatch(/mock|模拟/i)
    }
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
    expect(screen.getByText(t('wallet.deposit.success.mockNote'))).toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.success.remoteNote'))).not.toBeInTheDocument()
  })

  it('确认仍为 pending 时保持等待支付', async () => {
    vi.spyOn(api.wallet, 'confirmDepositOrder').mockResolvedValueOnce({
      ok: true,
      status: 'pending',
    })

    const orderId = await submitDeposit()
    const paidButton = screen.getByRole('button', { name: t('wallet.deposit.pending.paid') })
    fireEvent.click(paidButton)

    await waitFor(() => {
      expect(api.wallet.confirmDepositOrder).toHaveBeenCalledWith(orderId)
      expect(paidButton).toBeEnabled()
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
