import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { getAccessToken, setAccessToken } from '../../lib/api/http/token'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import { LoginPage, RegisterPage } from './AuthPage'

function LocationProbe() {
  const location = useLocation()
  return <output data-testid="location">{location.pathname}</output>
}

function renderAuthPage(page: 'login' | 'register') {
  return renderWithProviders(
    <Routes>
      <Route path={`/${page}`} element={page === 'login' ? <LoginPage /> : <RegisterPage />} />
      <Route path="/wallet" element={<LocationProbe />} />
      <Route path="/wallet/withdraw" element={<LocationProbe />} />
    </Routes>,
    {
      initialEntries: [
        { pathname: `/${page}`, state: { from: { pathname: '/wallet/withdraw' } } },
      ],
    },
  )
}

beforeEach(() => setAccessToken(null))
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  setAccessToken(null)
})

describe('authentication pages', () => {
  it('validates username and password before logging in', async () => {
    const login = vi.spyOn(api.auth, 'login')
    renderAuthPage('login')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'ab' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'short' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    expect(await screen.findByText(t('auth.error.usernameLength'))).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))
    expect(await screen.findByText(t('auth.error.passwordLength'))).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'a'.repeat(33) } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))
    expect(await screen.findByText(t('auth.error.usernameLength'))).toBeInTheDocument()
    expect(login).not.toHaveBeenCalled()
  })

  it('stores the session token and returns to the requested wallet route', async () => {
    vi.spyOn(api.auth, 'login').mockResolvedValue({
      ok: true,
      session: {
        accessToken: 'token-login',
        expiresInSec: 900,
        requires2fa: false,
        user: { id: 'u-1', nickname: 'alice', level: 0, kycStatus: 'none' },
      },
    })
    renderAuthPage('login')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    expect(await screen.findByTestId('location')).toHaveTextContent('/wallet/withdraw')
    expect(getAccessToken()).toBe('token-login')
  })

  it('defaults to the wallet route after login without a requested destination', async () => {
    vi.spyOn(api.auth, 'login').mockResolvedValue({
      ok: true,
      session: {
        accessToken: 'token-default',
        expiresInSec: 900,
        requires2fa: false,
        user: { id: 'u-1', nickname: 'alice', level: 0, kycStatus: 'none' },
      },
    })
    renderWithProviders(
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/wallet" element={<LocationProbe />} />
      </Routes>,
      { route: '/login' },
    )

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    expect(await screen.findByTestId('location')).toHaveTextContent('/wallet')
  })

  it('asks for an OTP after a challenge and resubmits it with credentials', async () => {
    const login = vi.spyOn(api.auth, 'login')
      .mockResolvedValueOnce({ ok: true, requires2fa: true })
      .mockResolvedValueOnce({
        ok: true,
        session: {
          accessToken: 'token-otp',
          expiresInSec: 900,
          requires2fa: false,
          user: { id: 'u-1', nickname: 'alice', level: 0, kycStatus: 'none' },
        },
      })
    renderAuthPage('login')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    const otp = await screen.findByLabelText(t('auth.otp'))
    fireEvent.change(otp, { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    await waitFor(() => expect(getAccessToken()).toBe('token-otp'))
    expect(login).toHaveBeenLastCalledWith({ login: 'alice', password: 'password8', otpCode: '123456' })
  })

  it('rejects an incomplete OTP without resubmitting credentials', async () => {
    const login = vi.spyOn(api.auth, 'login').mockResolvedValue({ ok: true, requires2fa: true })
    renderAuthPage('login')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'alice' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    const otp = await screen.findByLabelText(t('auth.otp'))
    fireEvent.change(otp, { target: { value: '123' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.login.submit') }))

    expect(await screen.findByText(t('auth.error.otpLength'))).toBeInTheDocument()
    expect(login).toHaveBeenCalledTimes(1)
  })

  it('applies the same username and password rules to registration', async () => {
    const register = vi.spyOn(api.auth, 'register')
    renderAuthPage('register')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'a'.repeat(33) } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'short' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.register.submit') }))
    expect(await screen.findByText(t('auth.error.usernameLength'))).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'bob' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.register.submit') }))
    expect(await screen.findByText(t('auth.error.passwordLength'))).toBeInTheDocument()
    expect(register).not.toHaveBeenCalled()
  })

  it('registers with validated credentials and stores the returned token', async () => {
    const register = vi.spyOn(api.auth, 'register').mockResolvedValue({
      ok: true,
      session: {
        accessToken: 'token-register',
        expiresInSec: 900,
        requires2fa: false,
        user: { id: 'u-2', nickname: 'bob', level: 0, kycStatus: 'none' },
      },
    })
    renderAuthPage('register')

    fireEvent.change(screen.getByLabelText(t('auth.login')), { target: { value: 'bob' } })
    fireEvent.change(screen.getByLabelText(t('auth.password')), { target: { value: 'password8' } })
    fireEvent.click(screen.getByRole('button', { name: t('auth.register.submit') }))

    await waitFor(() => expect(getAccessToken()).toBe('token-register'))
    expect(register).toHaveBeenCalledWith({ login: 'bob', password: 'password8' })
    expect(await screen.findByTestId('location')).toHaveTextContent('/wallet/withdraw')
  })
})
