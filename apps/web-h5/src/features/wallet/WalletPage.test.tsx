import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import WalletPage from './WalletPage'

afterEach(cleanup)

describe('WalletPage', () => {
  it('渲染总资产、打码进度与按日分组的流水行', async () => {
    renderWithProviders(<WalletPage />, { route: '/wallet' })

    expect(await screen.findByText(t('wallet.total'))).toBeInTheDocument()
    // 总资产 = available 123456 + locked 20000 + bonus 5000（整数分）
    expect(await screen.findByText(formatMoney(148_456, 'CNY'))).toBeInTheDocument()

    // 流水 12 条跨 3 天：今日 / 昨日 / 更早
    expect(await screen.findByText(t('wallet.group.today'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.group.yesterday'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.group.earlier'))).toBeInTheDocument()

    // 正负金额带符号、pending 角标
    expect(screen.getByText('+¥398.06')).toBeInTheDocument()
    expect(screen.getByText(t('wallet.tx.pending'))).toBeInTheDocument()
    expect(screen.getByText(t('wallet.wager.title'))).toBeInTheDocument()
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
