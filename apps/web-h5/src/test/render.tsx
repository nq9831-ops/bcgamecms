import { render } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { AppProviders } from '../app/providers'

export type RenderWithProvidersOptions = {
  /** 初始路由，默认 '/'。 */
  route?: string
}

// 测试渲染辅助：MemoryRouter + AppProviders（QueryClient），供页面/组件测试复用。
export function renderWithProviders(
  ui: ReactElement,
  { route = '/' }: RenderWithProvidersOptions = {},
) {
  return render(
    <AppProviders>
      <MemoryRouter initialEntries={[route]}>{ui}</MemoryRouter>
    </AppProviders>,
  )
}
