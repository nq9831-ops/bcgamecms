import { screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import LobbyPage from './LobbyPage'

describe('LobbyPage（游戏大厅）', () => {
  it('渲染 Large Title、快捷入口，并异步加载游戏网格', async () => {
    renderWithProviders(<LobbyPage />, { route: '/' })

    expect(
      screen.getByRole('heading', { level: 1, name: t('lobby.title') }),
    ).toBeInTheDocument()
    expect(screen.getByRole('link', { name: t('lobby.search') })).toHaveAttribute(
      'href',
      '/search',
    )

    // 快捷四宫格：充值 / 提现 / 活动为链接，客服为按钮
    expect(screen.getByRole('link', { name: t('lobby.quickDeposit') })).toHaveAttribute(
      'href',
      '/wallet/deposit',
    )
    expect(screen.getByRole('link', { name: t('lobby.quickWithdraw') })).toHaveAttribute(
      'href',
      '/wallet/withdraw',
    )
    expect(screen.getByRole('link', { name: t('lobby.quickPromo') })).toHaveAttribute(
      'href',
      '/promo',
    )
    expect(screen.getByRole('button', { name: t('lobby.quickSupport') })).toBeInTheDocument()

    // 200ms mock：用 findBy* 等待游戏卡片出现
    expect((await screen.findAllByText('极速百家乐')).length).toBeGreaterThan(0)
    expect(screen.getAllByRole('link', { name: /极速百家乐/ })[0]).toHaveAttribute(
      'href',
      '/game/speed-baccarat',
    )
  })
})
