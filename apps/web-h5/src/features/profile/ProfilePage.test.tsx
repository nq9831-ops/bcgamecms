import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { useLocaleStore } from '../../app/stores/locale'
import { useThemeStore } from '../../app/stores/theme'
import { getAccessToken, setAccessToken } from '../../lib/api/http/token'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import ProfilePage from './ProfilePage'

beforeEach(() => {
  useThemeStore.getState().setTheme('dark')
  useLocaleStore.getState().setLocale('zh-CN')
  setAccessToken('token-profile')
})

afterEach(() => {
  cleanup()
  setAccessToken(null)
})

function LocationProbe() {
  return <output data-testid="location">{useLocation().pathname}</output>
}

describe('ProfilePage', () => {
  it.each([
    ['auth.login.submit', '/login'],
    ['auth.register.submit', '/register'],
  ])('shows a logged-out entry to %s', async (label, destination) => {
    setAccessToken(null)
    renderWithProviders(
      <Routes>
        <Route path="/profile" element={<ProfilePage />} />
        <Route path={destination} element={<LocationProbe />} />
      </Routes>,
      { route: '/profile' },
    )

    fireEvent.click(screen.getByRole('button', { name: t(label) }))

    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(destination))
    expect(screen.queryByRole('button', { name: t('profile.logout') })).not.toBeInTheDocument()
  })

  it('主题开关切换 documentElement.dataset.theme', async () => {
    renderWithProviders(<ProfilePage />, { route: '/profile' })

    // 等待 mock 资料返回，避免查询在用例结束后落库产生 act 噪声。
    expect(await screen.findByText('ID U20261128')).toBeInTheDocument()

    const themeSwitch = screen.getByRole('switch', { name: t('profile.theme') })
    expect(themeSwitch).toHaveAttribute('aria-checked', 'true')

    fireEvent.click(themeSwitch)

    expect(document.documentElement.dataset.theme).toBe('light')
    expect(themeSwitch).toHaveAttribute('aria-checked', 'false')
  })

  it('语言分段控件切到 English 后更新 store 与 html lang', async () => {
    renderWithProviders(<ProfilePage />, { route: '/profile' })

    expect(await screen.findByText('ID U20261128')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('radio', { name: 'English' }))

    expect(useLocaleStore.getState().locale).toBe('en-US')
    expect(document.documentElement.lang).toBe('en-US')
    expect(screen.getByRole('radio', { name: 'English' })).toHaveAttribute(
      'aria-checked',
      'true',
    )
  })

  it('实名认证行点击后展示当前认证状态弹层', async () => {
    renderWithProviders(<ProfilePage />, { route: '/profile' })

    expect(await screen.findByText('ID U20261128')).toBeInTheDocument()
    const kycRow = screen.getByRole('button', { name: /实名认证/ })
    fireEvent.click(kycRow)

    expect(screen.getByRole('dialog', { name: '实名认证' })).toBeInTheDocument()
    expect(screen.getByText('您已完成实名认证，无需重复提交。')).toBeInTheDocument()
  })

  it('clears the session and returns to login after logout', async () => {
    setAccessToken('token-profile')
    renderWithProviders(
      <Routes>
        <Route path="/profile" element={<ProfilePage />} />
        <Route path="/login" element={<LocationProbe />} />
      </Routes>,
      { route: '/profile' },
    )

    fireEvent.click(await screen.findByRole('button', { name: t('profile.logout') }))
    fireEvent.click(screen.getByRole('button', { name: t('profile.logout.confirm') }))

    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/login'))
    expect(getAccessToken()).toBeNull()
  })

  it.each([
    ['profile.kyc.open', '/kyc'],
    ['profile.security', '/security'],
    ['profile.other.responsible', '/responsible'],
  ])('%s opens the connected account page', async (label, destination) => {
    renderWithProviders(
      <Routes>
        <Route path="/profile" element={<ProfilePage />} />
        <Route path={destination} element={<LocationProbe />} />
      </Routes>,
      { route: '/profile' },
    )

    if (label === 'profile.kyc.open') {
      fireEvent.click(await screen.findByRole('button', { name: /实名认证/ }))
      fireEvent.click(screen.getByRole('button', { name: t(label) }))
    } else {
      fireEvent.click(await screen.findByRole('button', { name: t(label) }))
    }

    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(destination))
  })
})
