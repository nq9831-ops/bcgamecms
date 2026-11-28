import { QueryClient } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter, type InitialEntry } from 'react-router-dom'
import { AppProviders } from '../app/providers'

export type RenderWithProvidersOptions = {
  /** 初始路由，默认 '/'。 */
  route?: string
  initialEntries?: InitialEntry[]
}

// 测试渲染辅助：MemoryRouter + AppProviders（QueryClient），供页面/组件测试复用。
export function renderWithProviders(
  ui: ReactElement,
  { route = '/', initialEntries }: RenderWithProvidersOptions = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <AppProviders client={client}>
      <MemoryRouter initialEntries={initialEntries ?? [route]}>{ui}</MemoryRouter>
    </AppProviders>,
  )
}
