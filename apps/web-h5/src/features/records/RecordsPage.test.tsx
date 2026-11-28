import { useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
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
  it('默认充值 Tab：展示钱包充值流水，金额/时间本地化', async () => {
    renderPage()

    expect(await screen.findAllByTestId('tx-row')).toHaveLength(2)
    expect(screen.getByText('银行卡快捷充值')).toBeInTheDocument()
    expect(screen.getByText('+¥500.00')).toBeInTheDocument()
    expect(screen.getAllByText(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/).length).toBeGreaterThan(0)
    expect(screen.getByText('已加载 2 条')).toBeInTheDocument()
  })

  it('切换提现 Tab：仅展示提现流水', async () => {
    renderPage()
    await screen.findAllByTestId('tx-row')

    fireEvent.click(screen.getByRole('tab', { name: '提现' }))

    await waitFor(() => expect(screen.getAllByTestId('tx-row')).toHaveLength(2))
    expect(screen.getByText('提现至银行卡 **** 8842')).toBeInTheDocument()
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
    vi.spyOn(api.wallet, 'listTransactions').mockResolvedValue({
      items: [],
      nextCursor: null,
      hasMore: false,
    })
    renderPage()

    expect(await screen.findByText('暂无流水')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '去充值' })).toBeInTheDocument()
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
