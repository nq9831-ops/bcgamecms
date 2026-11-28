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
  it('领取成功后按钮变为已领取', async () => {
    const claimSpy = vi.spyOn(api.promo, 'claimPromo').mockResolvedValue({ ok: true })
    renderPage()

    const card = await screen.findByTestId('promo-card-p-first-deposit')
    fireEvent.click(within(card).getByRole('button', { name: '可领取' }))

    await waitFor(() => {
      expect(within(card).getByRole('button', { name: '已领取' })).toBeDisabled()
    })
    expect(claimSpy).toHaveBeenCalledWith('p-first-deposit')
  })

  it('无活动时展示空态', async () => {
    vi.spyOn(api.promo, 'listPromos').mockResolvedValue([])
    renderPage()

    expect(await screen.findByText('暂无活动')).toBeInTheDocument()
  })
})
