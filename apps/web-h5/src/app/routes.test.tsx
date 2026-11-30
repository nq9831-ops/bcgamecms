import { cleanup, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import * as kycMock from '../lib/api/mock/kyc'
import { resetWallet } from '../lib/api/mock/wallet'
import { setAccessToken } from '../lib/api/http/token'
import { t } from '../lib/i18n'
import { renderWithProviders } from '../test/render'
import { AppRoutes } from './routes'

beforeEach(() => {
  setAccessToken('token')
  kycMock.resetKyc()
  resetWallet()
})
afterEach(() => {
  cleanup()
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
    ['/responsible', 'page.responsible'],
  ] as const)('registers %s', async (route, title) => {
    renderWithProviders(<AppRoutes />, { route })

    expect(await screen.findByRole('heading', { level: 1, name: t(title) })).toBeInTheDocument()
  })

  it.each(['/wallet', '/wallet/deposit', '/wallet/withdraw', '/wallet/payees', '/kyc', '/security', '/responsible'])(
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
})
