import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { resetWallet, seedWithdrawalComplianceFailure } from '../../lib/api/mock/wallet'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import WithdrawPage from './WithdrawPage'

beforeEach(() => resetWallet())
afterEach(() => {
  cleanup()
  resetWallet()
  vi.restoreAllMocks()
  vi.unstubAllEnvs()
})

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

  it('selects a payee and submits payeeId instead of a legacy methodId', async () => {
    const bank = await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    const alipay = await api.wallet.createPayee({ name: 'Alipay Account', accountNo: '13800138000', method: 'alipay' })
    const submit = vi.spyOn(api.wallet, 'submitWithdraw')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const alipayOption = await screen.findByRole('radio', { name: /Alipay Account/ })
    fireEvent.click(alipayOption)
    expect(alipayOption).toHaveAttribute('aria-checked', 'true')
    expect(screen.queryByRole('radio', { name: /Bank Account/ })).toHaveAttribute('aria-checked', 'false')

    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    await waitFor(() => expect(submit.mock.calls[0]?.[0]).toEqual({
      payeeId: alipay.id,
      methodId: 'wm-alipay',
      amountMinor: 100_000,
    }))
    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
    expect(bank.id).not.toBe(alipay.id)
  })

  it('提交提现时携带可选的动态验证码', async () => {
    await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    const submit = vi.spyOn(api.wallet, 'submitWithdraw')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.otpLabel')), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    await waitFor(() => expect(submit.mock.calls[0]?.[0]).toEqual({
      payeeId: expect.any(String),
      methodId: 'wm-bank',
      amountMinor: 100_000,
      otpCode: '123456',
    }))
  })

  it('展示提现动态验证码错误且不进入成功页', async () => {
    await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    vi.spyOn(api.wallet, 'submitWithdraw').mockResolvedValueOnce({ ok: false, message: 'auth.error.invalidCode' })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.otpLabel')), { target: { value: '000000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByRole('alert')).toHaveTextContent(t('auth.error.invalidCode'))
    expect(screen.queryByRole('heading', { name: t('wallet.withdraw.status.title') })).not.toBeInTheDocument()
  })

  it('links to payee management when no payout account exists', async () => {
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByText(t('payees.empty'))).toBeInTheDocument()
    expect(screen.getByRole('link', { name: t('payees.manage') })).toHaveAttribute('href', '/wallet/payees')
  })

  it('keeps the legacy methodId submission when no payee exists in mock mode', async () => {
    const submit = vi.spyOn(api.wallet, 'submitWithdraw')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const method = await screen.findByRole('radio', { name: /银行卡/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    await waitFor(() => expect(submit.mock.calls[0]?.[0]).toEqual({ methodId: 'wm-bank', amountMinor: 100_000 }))
    expect(method).toHaveAttribute('aria-checked', 'true')
    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
  })

  it('submits a CNY withdrawal for a WeChat payee', async () => {
    await api.wallet.createPayee({ name: 'WeChat Account', accountNo: 'wxpay-alice', method: 'wechat' })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /WeChat Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
    await waitFor(async () => {
      expect(await api.wallet.listWithdrawalOrders({ status: 'pending' })).toMatchObject({ items: [{ amountMinor: 100_000, currency: 'CNY' }] })
    })
  })

  it('validates payee withdrawals against the available balance', async () => {
    await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '2000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByText(t('wallet.withdraw.error.insufficient'))).toBeInTheDocument()
  })

  it('shows compliance errors returned by submitWithdraw', async () => {
    await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    seedWithdrawalComplianceFailure('KYC_REQUIRED')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByText(t('wallet.withdraw.error.kycRequired'))).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: t('wallet.withdraw.status.title') })).not.toBeInTheDocument()
  })

  it('does not offer legacy methods when remote payees are empty', async () => {
    vi.stubEnv('VITE_USE_MOCK', 'false')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByText(t('payees.empty'))).toBeInTheDocument()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
  })

  it('does not use legacy methods when remote payees fail to load', async () => {
    vi.stubEnv('VITE_USE_MOCK', 'false')
    vi.spyOn(api.wallet, 'listPayees').mockRejectedValueOnce(new Error('offline'))
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByText(t('wallet.error.loadFailed'))).toBeInTheDocument()
  })

  it('同一提现意图重试复用幂等键，避免重复建单', async () => {
    await api.wallet.createPayee({ name: 'Bank Account', accountNo: '6222021234567890', method: 'bank' })
    const submit = vi
      .spyOn(api.wallet, 'submitWithdraw')
      .mockResolvedValueOnce({ ok: false, message: 'wallet.error.insufficient' })
      .mockResolvedValueOnce({ ok: true, requestId: 'w-retry' })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    const button = screen.getByRole('button', { name: t('wallet.withdraw.submit') })
    fireEvent.click(button)

    expect(await screen.findByText(t('wallet.error.insufficient'))).toBeInTheDocument()
    fireEvent.click(button)

    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
    expect(submit).toHaveBeenCalledTimes(2)
    const firstKey = submit.mock.calls[0]?.[1]?.idempotencyKey
    const secondKey = submit.mock.calls[1]?.[1]?.idempotencyKey
    expect(firstKey).toBeTruthy()
    expect(secondKey).toBe(firstKey)
  })
})
