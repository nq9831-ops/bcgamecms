import { useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { renderWithProviders } from '../../test/render'
import PromoPage from './PromoPage'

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
      <PromoPage />
    </>,
    { route: '/promo' },
  )
}

afterEach(() => {
  cleanup()
  queryClient?.clear()
  vi.restoreAllMocks()
})

describe('PromoPage', () => {
  it('领取成功后刷新服务端进度并更新按钮', async () => {
    const initial = {
      id: 'p-first-deposit', title: 'Bonus', description: 'Deposit bonus', tag: 'welcome',
      rewardMinor: 1000, currency: 'CNY' as const, endsAtMs: Date.parse('2027-11-30T00:00:00Z'),
      claimed: false, progress: 100, requiredMinor: 2000, accruedMinor: 2000, wageringStatus: 'completed' as const,
    }
    const list = vi.spyOn(api.promo, 'listPromos')
      .mockResolvedValueOnce([initial])
      .mockResolvedValueOnce([{ ...initial, claimed: true, progress: 100, accruedMinor: 2000, wageringStatus: 'completed' }])
    vi.spyOn(api.promo, 'claimPromo').mockResolvedValue({ ok: true })
    renderPage()

    const card = await screen.findByTestId('promo-card-p-first-deposit')
    expect(within(card).getByRole('progressbar')).toHaveAttribute('aria-valuenow', '100')
    fireEvent.click(within(card).getByRole('button', { name: '可领取' }))

    await waitFor(() => {
      expect(within(card).getByRole('button', { name: '已领取' })).toBeDisabled()
      expect(within(card).getByRole('progressbar')).toHaveAttribute('aria-valuenow', '100')
    })
    expect(list).toHaveBeenCalledTimes(2)
  })

  it('无活动时展示空态', async () => {
    vi.spyOn(api.promo, 'listPromos').mockResolvedValue([])
    renderPage()

    expect(await screen.findByText('暂无活动')).toBeInTheDocument()
  })
})
