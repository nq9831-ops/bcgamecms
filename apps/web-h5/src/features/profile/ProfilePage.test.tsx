import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { useLocaleStore } from '../../app/stores/locale'
import { useThemeStore } from '../../app/stores/theme'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import ProfilePage from './ProfilePage'

beforeEach(() => {
  useThemeStore.getState().setTheme('dark')
  useLocaleStore.getState().setLocale('zh-CN')
})

afterEach(cleanup)

describe('ProfilePage', () => {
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

    const kycRow = await screen.findByRole('button', { name: /实名认证/ })
    fireEvent.click(kycRow)

    expect(screen.getByRole('dialog', { name: '实名认证' })).toBeInTheDocument()
    expect(screen.getByText('您已完成实名认证，无需重复提交。')).toBeInTheDocument()
  })
})
