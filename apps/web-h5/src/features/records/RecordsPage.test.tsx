import { useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import RecordsPage from './RecordsPage'

// AppProviders 复用模块级 QueryClient：用探针拿到实例，测试间清空缓存避免串数据。
let queryClient: QueryClient | null = null

function QueryClientProbe() {
  const client = useQueryClient()
  useEffect(() => {
    queryClient = client
  }, [client])
  return null
}

function renderPage() {
  return renderWithProviders(
    <>
      <QueryClientProbe />
      <RecordsPage />
    </>,
    { route: '/records' },
  )
}

afterEach(() => {
  cleanup()
  queryClient?.clear()
  vi.restoreAllMocks()
})

describe('RecordsPage（记录：充值 / 提现 / 注单）', () => {
  it('默认充值 Tab：调用充值订单接口并展示订单状态', async () => {
    const listDepositOrders = vi.spyOn(api.wallet, 'listDepositOrders').mockResolvedValue({
      items: [
        {
          id: 'DEP-001',
          channelId: 'channel-bank',
          amountMinor: 50_000,
          currency: 'CNY',
          status: 'pending',
          createdAtMs: Date.UTC(2026, 10, 28, 9, 31),
        },
        {
          id: 'DEP-002',
          channelId: 'channel-alipay',
          amountMinor: 100_000,
          currency: 'CNY',
          status: 'success',
          createdAtMs: Date.UTC(2026, 10, 27, 20, 30),
        },
      ],
      nextCursor: null,
      hasMore: false,
    })
    renderPage()

    expect(await screen.findAllByTestId('order-row')).toHaveLength(2)
    expect(screen.getByText('DEP-001')).toBeInTheDocument()
    expect(screen.getByText('DEP-002')).toBeInTheDocument()
    expect(screen.getByText('+¥500.00')).toBeInTheDocument()
    expect(screen.getByText('+¥1,000.00')).toBeInTheDocument()
    expect(screen.getByText('处理中')).toBeInTheDocument()
    expect(screen.getByText('成功')).toBeInTheDocument()
    expect(screen.getAllByText(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/).length).toBeGreaterThan(0)
    expect(screen.getByText('已加载 2 条')).toBeInTheDocument()
    expect(listDepositOrders).toHaveBeenCalledWith({ cursor: null, limit: 5 })
  })

  it('切换提现 Tab：调用提现订单接口并展示订单状态', async () => {
    vi.spyOn(api.wallet, 'listDepositOrders').mockResolvedValue({
      items: [],
      nextCursor: null,
      hasMore: false,
    })
    const listWithdrawalOrders = vi.spyOn(api.wallet, 'listWithdrawalOrders').mockResolvedValue({
      items: [
        {
          id: 'WDR-001',
          payeeId: 'payee-bank',
          amountMinor: 100_000,
          feeMinor: 200,
          currency: 'CNY',
          status: 'reviewing',
          createdAtMs: Date.UTC(2026, 10, 27, 22, 10),
        },
      ],
      nextCursor: null,
      hasMore: false,
    })
    renderPage()
    await screen.findByText('暂无订单')

    fireEvent.click(screen.getByRole('tab', { name: '提现' }))

    expect(await screen.findAllByTestId('order-row')).toHaveLength(1)
    expect(screen.getByText('WDR-001')).toBeInTheDocument()
    expect(screen.getByText('-¥1,000.00')).toBeInTheDocument()
    expect(screen.getByText('审核中')).toBeInTheDocument()
    expect(listWithdrawalOrders).toHaveBeenCalledWith({ cursor: null, limit: 5 })
  })

  it('充值订单保持 cursor 分页并在加载更多时追加', async () => {
    const listDepositOrders = vi.spyOn(api.wallet, 'listDepositOrders')
      .mockResolvedValueOnce({
        items: [
          {
            id: 'DEP-PAGE-1',
            channelId: 'channel-bank',
            amountMinor: 10_000,
            currency: 'CNY',
            status: 'paid',
            createdAtMs: Date.UTC(2026, 10, 28, 9, 31),
          },
        ],
        nextCursor: 'deposit-cursor-2',
        hasMore: true,
      })
      .mockResolvedValueOnce({
        items: [
          {
            id: 'DEP-PAGE-2',
            channelId: 'channel-bank',
            amountMinor: 20_000,
            currency: 'CNY',
            status: 'cancelled',
            createdAtMs: Date.UTC(2026, 10, 27, 9, 31),
          },
        ],
        nextCursor: null,
        hasMore: false,
      })
    renderPage()

    expect(await screen.findByText('DEP-PAGE-1')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '加载更多' }))

    expect(await screen.findByText('DEP-PAGE-2')).toBeInTheDocument()
    expect(screen.getAllByTestId('order-row')).toHaveLength(2)
    expect(screen.getByText('已加载 2 条')).toBeInTheDocument()
    expect(screen.getByText('没有更多了')).toBeInTheDocument()
    expect(listDepositOrders).toHaveBeenNthCalledWith(2, { cursor: 'deposit-cursor-2', limit: 5 })
  })

  it('注单 Tab：cursor 分页加载更多（5 → 10）', async () => {
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: '注单' }))

    expect(await screen.findAllByTestId('bet-row')).toHaveLength(5)
    expect(screen.getByText('已加载 5 条')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '加载更多' }))

    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(10))
    expect(await screen.findByText('没有更多了')).toBeInTheDocument()
  })

  it('注单 Tab：不展示 mock-only 提示', async () => {
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: '注单' }))

    expect(await screen.findAllByTestId('bet-row')).toHaveLength(5)
    expect(screen.queryByText(/mock|模拟/i)).not.toBeInTheDocument()
  })

  it('注单状态筛选走服务端过滤：已结算仅赢/输', async () => {
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: '注单' }))
    await screen.findAllByTestId('bet-row')

    fireEvent.click(screen.getByRole('tab', { name: '已结算' }))
    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(5))

    fireEvent.click(screen.getByRole('button', { name: '加载更多' }))
    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(6))
    expect(screen.getAllByText('赢').length + screen.getAllByText('输').length).toBe(6)
  })

  it('充值空态：展示去充值入口', async () => {
    vi.spyOn(api.wallet, 'listDepositOrders').mockResolvedValue({
      items: [],
      nextCursor: null,
      hasMore: false,
    })
    renderPage()

    expect(await screen.findByText('暂无订单')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '去充值' })).toBeInTheDocument()
  })

  it.each([
    ['充值', 'listDepositOrders'],
    ['提现', 'listWithdrawalOrders'],
  ] as const)('%s订单加载失败展示订单专用错误文案', async (tab, method) => {
    vi.spyOn(api.wallet, 'listDepositOrders').mockRejectedValue(new Error('network'))
    vi.spyOn(api.wallet, 'listWithdrawalOrders').mockRejectedValue(new Error('network'))
    renderPage()

    if (tab === '提现') fireEvent.click(screen.getByRole('tab', { name: tab }))

    expect(await screen.findByText('订单加载失败')).toBeInTheDocument()
    expect(screen.getByText('充值或提现订单暂时无法加载，请稍后重试。')).toBeInTheDocument()
    expect(screen.queryByText('注单加载失败')).not.toBeInTheDocument()
    expect(api.wallet[method]).toHaveBeenCalled()
  })

  it('订单错误文案支持中英文', () => {
    expect(t('records.order.error', { lng: 'zh-CN' })).toBe('订单加载失败')
    expect(t('records.order.errorDesc', { lng: 'en-US' })).toBe(
      'Deposit and withdrawal orders are temporarily unavailable. Please try again later.',
    )
  })

  it('注单空态：展示去游戏入口', async () => {
    vi.spyOn(api.records, 'listBets').mockResolvedValue({
      items: [],
      nextCursor: null,
      hasMore: false,
    })
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: '注单' }))

    expect(await screen.findByText('暂无注单')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '去游戏' })).toBeInTheDocument()
  })
})
