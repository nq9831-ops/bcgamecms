import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import LobbyPage from './LobbyPage'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  window.history.replaceState({}, '', '/')
})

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

  it('默认数据源仍走 legacy /banners，不请求 CMS 投放', async () => {
    const legacy = vi.spyOn(api.lobby, 'getBanners')
    const cms = vi.spyOn(api.lobby, 'getCmsBanners')

    renderWithProviders(<LobbyPage />, { route: '/' })
    expect((await screen.findAllByText('首存 100% 加赠，最高 ¥1,888')).length).toBeGreaterThan(0)
    expect(legacy).toHaveBeenCalled()
    expect(cms).not.toHaveBeenCalled()
  })

  it('bannerSource=cms 灰度开关切换到 CMS 内容投放', async () => {
    window.history.replaceState({}, '', '/?bannerSource=cms')
    const legacy = vi.spyOn(api.lobby, 'getBanners')
    const cms = vi.spyOn(api.lobby, 'getCmsBanners')

    renderWithProviders(<LobbyPage />, { route: '/?bannerSource=cms' })
    expect((await screen.findAllByText('首存 100% 加赠，最高 ¥1,888')).length).toBeGreaterThan(0)
    expect(cms).toHaveBeenCalled()
    expect(legacy).not.toHaveBeenCalled()
  })

  it('分类查询失败显示错误与重试，而不是永久骨架', async () => {
    const categories = await api.lobby.listCategories()
    vi.spyOn(api.lobby, 'listCategories')
      .mockRejectedValueOnce(new Error('network'))
      .mockResolvedValueOnce(categories)

    renderWithProviders(<LobbyPage />, { route: '/' })
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(t('lobby.loadError'))

    fireEvent.click(within(alert).getByRole('button', { name: t('common.retry') }))
    expect(await screen.findByRole('radio', { name: '真人' })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
