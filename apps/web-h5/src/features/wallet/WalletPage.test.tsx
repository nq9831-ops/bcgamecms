import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { t } from '../../lib/i18n'
import { api } from '../../lib/api'
import { resetWallet } from '../../lib/api/mock/wallet'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import WalletPage from './WalletPage'

beforeEach(() => resetWallet())
afterEach(() => {
  cleanup()
  resetWallet()
  vi.restoreAllMocks()
})

describe('WalletPage', () => {
  it('渲染总资产、打码进度与按日分组的流水行', async () => {
    renderWithProviders(<WalletPage />, { route: '/wallet' })

    expect(await screen.findByText(t('wallet.total'))).toBeInTheDocument()
    // 总资产 = available 123456 + locked 20000 + pending 12345 + bonus 5000（整数分）
    expect(await screen.findByText(formatMoney(160_801, 'CNY'))).toBeInTheDocument()

    // 流水 12 条跨 3 天：今日 / 昨日 / 更早
    expect(await screen.findByText(t('wallet.group.today'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.group.yesterday'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.group.earlier'))).toBeInTheDocument()

    // 正负金额带符号、pending 角标
    expect(screen.getByText('+¥398.06')).toBeInTheDocument()
    expect(screen.getByText(t('wallet.tx.pending'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.wager.title'))).toBeInTheDocument()
  })

  it('展示可用、冻结、待入账和红利四个余额桶', async () => {
    renderWithProviders(<WalletPage />, { route: '/wallet' })

    expect(await screen.findByText(formatMoney(123_456, 'CNY'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.available'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.locked'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.pending'))).toBeInTheDocument()
    expect(screen.getAllByText(t('wallet.bonus')).length).toBeGreaterThan(0)
    expect(screen.getByText(formatMoney(20_000, 'CNY'))).toBeInTheDocument()
    expect(screen.getByText(formatMoney(12_345, 'CNY'))).toBeInTheDocument()
    expect(screen.getByText(formatMoney(5_000, 'CNY'))).toBeInTheDocument()
  })

  it('充值确认返回服务端余额且重复确认不会重复入账', async () => {
    const before = await api.wallet.getSummary()
    const created = await api.wallet.createDepositOrder({
      channelId: 'dc-bank-quick',
      amountMinor: 50_000,
    })
    expect(created.status).toBe('pending')
    expect(api.wallet.confirmDepositOrder).toBeTypeOf('function')
    expect(created.orderId).toBeDefined()

    const confirmed = await api.wallet.confirmDepositOrder(created.orderId!)
    expect(confirmed).toEqual({
      ok: true,
      orderId: created.orderId,
      status: 'paid',
      balanceAfterMinor: 173_456,
    })
    expect(await api.wallet.confirmDepositOrder(created.orderId!)).toEqual(confirmed)
    expect((await api.wallet.getSummary()).availableMinor).toBe(before.availableMinor + 50_000)
  })

  it('summary 查询失败显示错误与重试，成功后退出骨架', async () => {
    const summary = await api.wallet.getSummary()
    vi.spyOn(api.wallet, 'getSummary')
      .mockRejectedValueOnce(new Error('network'))
      .mockResolvedValueOnce(summary)

    renderWithProviders(<WalletPage />, { route: '/wallet' })
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(t('wallet.error.loadFailed'))
    expect(alert.querySelector('.animate-pulse')).toBeNull()

    fireEvent.click(within(alert).getByRole('button', { name: t('common.retry') }))
    expect(await screen.findByText(formatMoney(160_801, 'CNY'))).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('打码进度使用服务端 required/accrued 汇总', async () => {
    const summary = await api.wallet.getSummary()
    vi.spyOn(api.wallet, 'getSummary').mockResolvedValue({
      ...summary,
      wagerRequiredMinor: 2000,
      wagerDoneMinor: 500,
    })
    renderWithProviders(<WalletPage />, { route: '/wallet' })

    const progress = await screen.findByRole('progressbar', { name: t('wallet.wager.title') })
    expect(progress).toHaveAttribute('aria-valuenow', '25')
    expect(progress).toHaveAttribute('aria-valuetext', '25%')
    expect(progress).not.toHaveTextContent('示例')
  })

  it('无服务端打码要求时不展示进度条', async () => {
    const summary = await api.wallet.getSummary()
    vi.spyOn(api.wallet, 'getSummary').mockResolvedValue({
      ...summary,
      wagerRequiredMinor: 0,
      wagerDoneMinor: 0,
    })
    renderWithProviders(<WalletPage />, { route: '/wallet' })

    await screen.findByText(t('wallet.total'))
    expect(screen.queryByRole('progressbar', { name: t('wallet.wager.title') })).not.toBeInTheDocument()
  })

  it('USDT 分段与划转按钮均提示暂不可用', async () => {
    renderWithProviders(<WalletPage />, { route: '/wallet' })
    await screen.findByText(t('wallet.total'))

    fireEvent.click(screen.getByRole('radio', { name: 'USDT' }))
    expect(await screen.findByText(t('wallet.usdtUnavailable'))).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('wallet.transfer') }))
    expect(await screen.findByText(t('wallet.transferUnavailable'))).toBeInTheDocument()
  })
})
