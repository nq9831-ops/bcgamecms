// @vitest-environment jsdom
import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterAll, afterEach, beforeAll, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { remoteApi } from '../../lib/api/http/endpoints'
import { resetWallet } from '../../lib/api/mock/wallet'
import { server } from '../../lib/api/msw/server'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import WithdrawPage from './WithdrawPage'

// Select remoteApi before the page and api singleton are imported.
vi.hoisted(() => vi.stubEnv('VITE_USE_MOCK', 'false'))

beforeAll(() => server.listen({ onUnhandledFrame: 'error' }))
afterEach(() => {
  cleanup()
  server.resetHandlers()
  resetWallet()
  vi.unstubAllEnvs()
})
afterAll(() => server.close())

it('renders and submits a W18 page through remoteApi with MSW', async () => {
  expect(api).toBe(remoteApi)
  resetWallet()
  const unverified = await remoteApi.wallet.createPayee({
    name: 'Remote Pending Account', accountNo: 'TQn9Y2khEsLJW1ChVWFMSMeRDow5KcbLSE', method: 'usdt',
  })
  renderWithProviders(<WithdrawPage />, { route: '/wallet/withdraw' })

  expect(await screen.findByRole('radio', { name: /Demo Bank Account/ })).toBeEnabled()
  expect(screen.getByRole('radio', { name: /Remote Pending Account/ })).toBeDisabled()
  fireEvent.change(screen.getByLabelText(t('wallet.withdraw.amountLabel')), { target: { value: '200' } })
  fireEvent.click(screen.getByRole('button', { name: t('wallet.withdraw.submit') }))

  expect(await screen.findByRole('heading', { name: t('wallet.withdraw.status.title') })).toBeInTheDocument()
  expect((await remoteApi.wallet.listWithdrawalOrders()).items).toEqual([
    expect.objectContaining({ amountMinor: 20_000, status: 'pending' }),
  ])
  await expect(remoteApi.wallet.submitWithdraw({ payeeId: unverified.id, amountMinor: 10_000 })).resolves.toEqual({
    ok: false, message: 'wallet.withdraw.error.payeeNotVerified',
  })
})
