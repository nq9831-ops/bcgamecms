import { cleanup, screen } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { setAccessToken } from '../lib/api/http/token'
import { t } from '../lib/i18n'
import { renderWithProviders } from '../test/render'
import { RequireAuth } from './RequireAuth'

beforeEach(() => setAccessToken(null))
afterEach(() => {
  cleanup()
  setAccessToken(null)
})

describe('RequireAuth', () => {
  it.each(['/wallet', '/wallet/withdraw'])('redirects unauthenticated %s to login', async (route) => {
    renderWithProviders(
      <Routes>
        <Route path="/login" element={<h1>{t('page.login')}</h1>} />
        <Route element={<RequireAuth />}>
          <Route path="/wallet" element={<h1>private wallet</h1>} />
          <Route path="/wallet/withdraw" element={<h1>private withdrawal</h1>} />
          <Route path="/security" element={<h1>private security</h1>} />
        </Route>
      </Routes>,
      { route },
    )

    expect(await screen.findByRole('heading', { name: t('page.login') })).toBeInTheDocument()
    expect(screen.queryByText(/private/)).not.toBeInTheDocument()
  })

  it('renders protected content when a token exists', () => {
    setAccessToken('token')
    renderWithProviders(
      <Routes>
        <Route path="/login" element={<h1>{t('page.login')}</h1>} />
        <Route element={<RequireAuth />}>
          <Route path="/security" element={<h1>private security</h1>} />
        </Route>
      </Routes>,
      { route: '/security' },
    )

    expect(screen.getByText('private security')).toBeInTheDocument()
  })
})
