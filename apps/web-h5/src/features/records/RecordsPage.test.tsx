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

describe('RecordsPage', () => {
  it('切换 Tab 按状态过滤注单', async () => {
    renderPage()

    expect(await screen.findAllByTestId('bet-row')).toHaveLength(10)

    fireEvent.click(screen.getByRole('tab', { name: '未结算' }))
    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(2))

    fireEvent.click(screen.getByRole('tab', { name: '已结算' }))
    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(6))

    fireEvent.click(screen.getByRole('tab', { name: '已取消' }))
    await waitFor(() => expect(screen.getAllByTestId('bet-row')).toHaveLength(2))
  })

  it('无注单时展示空态与去游戏入口', async () => {
    vi.spyOn(api.records, 'listBets').mockResolvedValue([])
    renderPage()

    expect(await screen.findByText('暂无注单')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '去游戏' })).toBeInTheDocument()
  })
})
