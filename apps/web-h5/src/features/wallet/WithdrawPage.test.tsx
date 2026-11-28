import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { resetWallet, seedWithdrawalComplianceFailure } from '../../lib/api/mock/wallet'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import WithdrawPage from './WithdrawPage'

let queryClient: QueryClient | null = null
function QueryClientProbe() {
  const client = useQueryClient()
  useEffect(() => { queryClient = client }, [client])
  return null
}

beforeEach(() => resetWallet())
afterEach(() => {
  cleanup()
  queryClient?.clear()
  queryClient = null
  resetWallet()
  vi.restoreAllMocks()
  vi.unstubAllEnvs()
})

describe('WithdrawPage', () => {
  it('amount above the available balance shows an inline error', async () => {
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const input = await screen.findByLabelText(t('wallet.withdraw.amountLabel'))
    expect(screen.getByText(t('wallet.withdraw.available', { amount: formatMoney(123_456, 'CNY') }))).toBeInTheDocument()

    fireEvent.change(input, { target: { value: '2000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByText(t('wallet.withdraw.error.insufficient'))).toBeInTheDocument()
  })

  it('selects the seeded verified payee and submits payeeId instead of a legacy methodId', async () => {
    const submit = vi.spyOn(api.wallet, 'submitWithdraw')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const payeeOption = await screen.findByRole('radio', { name: /Demo Bank Account/ })
    expect(payeeOption).toHaveAttribute('aria-checked', 'true')
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    await waitFor(() => expect(submit.mock.calls[0]?.[0]).toEqual({ payeeId: 'PAYEE-SEED-001', amountMinor: 100_000 }))
    expect(submit.mock.calls[0]?.[0]).not.toHaveProperty('methodId')
    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
  })

  it('links to payee management alongside the seeded verified payee', async () => {
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByRole('link', { name: t('payees.manage') })).toHaveAttribute('href', '/wallet/payees')
    expect(await screen.findByRole('radio', { name: /Demo Bank Account/ })).toBeInTheDocument()
  })

  it('keeps the legacy methodId submission without showing the no-payee empty state', async () => {
    vi.spyOn(api.wallet, 'listPayees').mockResolvedValue([])
    const submit = vi.spyOn(api.wallet, 'submitWithdraw')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const method = await screen.findByRole('radio', { name: /银行卡/ })
    expect(screen.queryByText(t('payees.empty'))).not.toBeInTheDocument()
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    await waitFor(() => expect(submit.mock.calls[0]?.[0]).toEqual({ methodId: 'wm-bank', amountMinor: 100_000 }))
    expect(method).toHaveAttribute('aria-checked', 'true')
    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
  })

  it('disables newly created unverified payees with a clear verification message', async () => {
    const unverified = await api.wallet.createPayee({ name: 'New Bank Account', accountNo: '6222021234567890', method: 'bank' })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    const option = await screen.findByRole('radio', { name: /New Bank Account/ })
    expect(option).toBeDisabled()
    expect(screen.getByText(t('payees.unverifiedHint'))).toBeInTheDocument()
    expect(await api.wallet.listPayees()).toEqual(expect.arrayContaining([expect.objectContaining({ id: unverified.id, verified: false })]))
  })

  it('rejects an unverified payee in the mock withdrawal API', async () => {
    const payee = await api.wallet.createPayee({ name: 'New Bank Account', accountNo: '6222021234567890', method: 'bank' })

    await expect(api.wallet.submitWithdraw({ payeeId: payee.id, amountMinor: 100_000 })).resolves.toEqual({
      ok: false,
      message: 'wallet.withdraw.error.payeeNotVerified',
    })
  })

  it('uses the server-provided receipt fee and leaves unavailable ETA blank', async () => {
    vi.spyOn(api.wallet, 'submitWithdraw').mockResolvedValue({ ok: true, requestId: 'WDR-FEE', feeMinor: 200 })
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })
    await screen.findByRole('radio', { name: /Demo Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '100' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
    expect(screen.getByText('¥2.00')).toBeInTheDocument()
    expect(screen.getByText('¥98.00')).toBeInTheDocument()
    expect(screen.getByText('—')).toBeInTheDocument()
  })

  it('invalidates cached record orders after a successful withdrawal', async () => {
    renderWithProviders(<><QueryClientProbe /><WithdrawPage /></>, { route: '/wallet/withdraw' })
    await screen.findByRole('radio', { name: /Demo Bank Account/ })
    queryClient!.setQueryData(['records', 'orders', 'withdraw'], { pages: [], pageParams: [] })
    expect(queryClient!.getQueryState(['records', 'orders', 'withdraw'])?.isInvalidated).toBe(false)

    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
    await waitFor(() => expect(queryClient!.getQueryState(['records', 'orders', 'withdraw'])?.isInvalidated).toBe(true))
  })

  it('shows compliance errors returned by submitWithdraw', async () => {
    seedWithdrawalComplianceFailure('KYC_REQUIRED')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    await screen.findByRole('radio', { name: /Demo Bank Account/ })
    fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

    expect(await screen.findByText(t('wallet.withdraw.error.kycRequired'))).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: t('wallet.withdraw.status.title') })).not.toBeInTheDocument()
  })

  it('does not offer legacy methods when remote payees are empty', async () => {
    vi.stubEnv('VITE_USE_MOCK', 'false')
    vi.spyOn(api.wallet, 'listPayees').mockResolvedValue([])
    const methods = vi.spyOn(api.wallet, 'listWithdrawMethods')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByText(t('payees.empty'))).toBeInTheDocument()
    expect(methods).not.toHaveBeenCalled()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
  })

  it('does not use legacy methods when remote payees fail to load', async () => {
    vi.stubEnv('VITE_USE_MOCK', 'false')
    vi.spyOn(api.wallet, 'listPayees').mockRejectedValueOnce(new Error('offline'))
    const methods = vi.spyOn(api.wallet, 'listWithdrawMethods')
    renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

    expect(await screen.findByText(t('wallet.error.loadFailed'))).toBeInTheDocument()
    expect(methods).not.toHaveBeenCalled()
  })
})
