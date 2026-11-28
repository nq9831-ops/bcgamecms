import { cleanup, fireEvent, screen } from '@testing-library/react'
import { useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../lib/api'
import { setAccessToken } from '../lib/api/http/token'
import * as kycMock from '../lib/api/mock/kyc'
import { resetWallet } from '../lib/api/mock/wallet'
import { t } from '../lib/i18n'
import { renderWithProviders } from '../test/render'
import { AppRoutes } from './routes'

function LocationProbe() {
  const location = useLocation()
  return <output data-testid="location">{location.pathname}{location.search}{location.hash}</output>
}

beforeEach(() => {
  setAccessToken('token')
  kycMock.resetKyc()
  resetWallet()
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  setAccessToken(null)
  kycMock.resetKyc()
  resetWallet()
})

describe('W18 routes', () => {
  it.each([
    ['/login', 'page.login'],
    ['/register', 'page.register'],
    ['/kyc', 'page.kyc'],
    ['/security', 'page.security'],
    ['/wallet/payees', 'page.payees'],
  ] as const)('registers %s', async (route, title) => {
    renderWithProviders(<AppRoutes />, { route })

    expect(await screen.findByRole('heading', { level: 1, name: t(title) })).toBeInTheDocument()
  })

  it.each(['/wallet', '/wallet/deposit', '/wallet/withdraw', '/wallet/payees', '/kyc', '/security', '/records'])(
    'protects %s and preserves the return route',
    async (route) => {
      setAccessToken(null)
      renderWithProviders(<AppRoutes />, { route })

      expect(await screen.findByRole('heading', { level: 1, name: t('page.login') })).toBeInTheDocument()
    },
  )

  it('keeps the profile page available as the logged-out auth entry', async () => {
    setAccessToken(null)
    renderWithProviders(<AppRoutes />, { route: '/profile' })

    expect(await screen.findByRole('heading', { level: 1, name: t('profile.title') })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: t('auth.login.submit') })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: t('auth.register.submit') })).toBeInTheDocument()
  })

  it('does not request or display private wallet data on the logged-out profile', async () => {
    setAccessToken(null)
    const getSummary = vi.spyOn(api.wallet, 'getSummary')
    renderWithProviders(<AppRoutes />, { route: '/profile' })

    expect(await screen.findByRole('heading', { level: 1, name: t('profile.title') })).toBeInTheDocument()
    expect(getSummary).not.toHaveBeenCalled()
    expect(screen.queryByText('¥1,234.56')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: t('wallet.title') })).not.toBeInTheDocument()
  })

  it('returns to the original protected route after following the login redirect and signing in', async () => {
    setAccessToken(null)
    vi.spyOn(api.auth, 'login').mockResolvedValue({
      ok: true,
      session: {
        accessToken: 'token-return',
        expiresInSec: 900,
        requires2fa: false,
        user: { id: 'u-1', nickname: 'alice', level: 0, kycStatus: 'none' },
      },
    })
    renderWithProviders(<><AppRoutes /><LocationProbe /></>, {
      route: '/wallet/withdraw?payeeId=payee-1#amount',
    })

    expect(await screen.findByRole('heading', { level: 1, name: t('page.login') })).toBeInTheDocument()
    expect(screen.getByTestId('location')).toHaveTextContent('/login')
    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    expect(await screen.findByRole('heading', { level: 1, name: t('page.withdraw') })).toBeInTheDocument()
    expect(screen.getByTestId('location')).toHaveTextContent('/wallet/withdraw?payeeId=payee-1#amount')
  })
})
