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

async function submitDepositWithResult(result: Awaited<ReturnType<typeof api.wallet.createDepositOrder>>) {
  vi.spyOn(api.wallet, 'createDepositOrder').mockResolvedValue(result)
  renderWithProviders(<DepositPage />, { route: '/wallet/deposit' })

  fireEvent.change(await screen.findByLabelText(t('wallet.deposit.amountLabel')), { target: { value: '500' } })
  fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.next') }))
  fireEvent.click(await screen.findByRole('radio', { name: /银行卡快捷/ }))
  fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.submit') }))
}

const TRC20_ADDRESS = 'TQuTA1ExampleTrc20CollectionAddress'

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

  it('失败重试复用幂等键，成功建单后换用新键', async () => {
    const create = vi
      .spyOn(api.wallet, 'createDepositOrder')
      .mockResolvedValueOnce({ ok: false, message: 'wallet.deposit.error.createFailed' })
      .mockResolvedValueOnce({ ok: true, orderId: 'DEP-A', status: 'pending' })
      .mockResolvedValueOnce({ ok: true, orderId: 'DEP-B', status: 'pending' })
    renderWithProviders(<DepositPage />, { route: '/wallet/deposit' })

    fireEvent.change(await screen.findByLabelText(t('wallet.deposit.amountLabel')), { target: { value: '500' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.next') }))
    await screen.findByRole('radio', { name: /银行卡快捷/ })
    fireEvent.click(screen.getByRole('radio', { name: /银行卡快捷/ }))

    const submitButton = screen.getByRole('button', { name: t('wallet.deposit.submit') })
    fireEvent.click(submitButton)
    await vi.waitFor(() => expect(create).toHaveBeenCalledTimes(1))
    fireEvent.click(submitButton)

    expect(await screen.findByText('DEP-A')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: t('common.back') }))
    fireEvent.click(await screen.findByRole('button', { name: t('wallet.deposit.submit') }))

    expect(await screen.findByText('DEP-B')).toBeInTheDocument()
    expect(create).toHaveBeenCalledTimes(3)
    const retryKey = create.mock.calls[0]?.[1]?.idempotencyKey
    expect(create.mock.calls[1]?.[1]?.idempotencyKey).toBe(retryKey)
    expect(retryKey).toBeTruthy()
    expect(create.mock.calls[2]?.[1]?.idempotencyKey).not.toBe(retryKey)
  })

  it('链上分支：pending 展示 TRC20 网络标签、应付金额、收款地址与防呆提示', async () => {
    await submitDepositWithResult({
      ok: true,
      orderId: 'DEP-TRC-1',
      status: 'pending',
      payAddress: TRC20_ADDRESS,
      chain: 'trc20',
      payAmountMinor: 10_500_000,
      currency: 'USDT',
    })

    expect(await screen.findByText('DEP-TRC-1')).toBeInTheDocument()
    expect(screen.getByText(t('wallet.deposit.pending.chainTrc20'))).toBeInTheDocument()
    expect(screen.getByText(TRC20_ADDRESS)).toBeInTheDocument()
    expect(screen.getByText(formatMoney(10_500_000, 'USDT'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.deposit.pending.networkWarning'))).toBeInTheDocument()
  })

  it('链上分支：复制地址写入剪贴板并提示成功', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    await submitDepositWithResult({
      ok: true,
      orderId: 'DEP-TRC-2',
      status: 'pending',
      payAddress: TRC20_ADDRESS,
      chain: 'trc20',
      payAmountMinor: 10_500_000,
      currency: 'USDT',
    })
    await screen.findByText('DEP-TRC-2')

    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.pending.copyAddress') }))

    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith(TRC20_ADDRESS))
    expect(await screen.findByRole('status')).toHaveTextContent(t('wallet.copySuccess'))
  })

  it('链上分支：剪贴板不可用时降级复制，失败提示可见', async () => {
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: vi.fn().mockRejectedValue(new Error('denied')),
      },
    })

    await submitDepositWithResult({
      ok: true,
      orderId: 'DEP-TRC-3',
      status: 'pending',
      payAddress: TRC20_ADDRESS,
      chain: 'trc20',
      payAmountMinor: 10_500_000,
      currency: 'USDT',
    })
    await screen.findByText('DEP-TRC-3')

    fireEvent.click(screen.getByRole('button', { name: t('wallet.deposit.pending.copyAddress') }))

    expect(await screen.findByRole('alert')).toHaveTextContent(t('wallet.copyFailed'))
  })

  it('法币分支无回归：不展示网络标签、地址与防呆提示', async () => {
    await submitDeposit()

    expect(screen.queryByText(t('wallet.deposit.pending.chainTrc20'))).not.toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.pending.payAddress'))).not.toBeInTheDocument()
    expect(screen.queryByText(t('wallet.deposit.pending.networkWarning'))).not.toBeInTheDocument()
    // 应付金额仍按输入金额以 CNY 展示
    expect(screen.getAllByText(formatMoney(50_000, 'CNY')).length).toBeGreaterThan(0)
  })

  it('503 链上收款不可用：提示错误文案且不进入等待支付', async () => {
    await submitDepositWithResult({ ok: false, message: 'wallet.deposit.error.chainUnavailable' })

    expect(await screen.findByRole('alert')).toHaveTextContent(t('wallet.deposit.error.chainUnavailable'))
    expect(screen.queryByText(t('wallet.deposit.pending.title'))).not.toBeInTheDocument()
  })
})
