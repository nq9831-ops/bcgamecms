import { BrowserRouter } from 'react-router-dom'
import { AppProviders } from './providers'
import { AppRoutes } from './routes'
import { useLocaleStore } from './stores/locale'

export default function App() {
  // t() 直接读 i18next，非响应式；切换语言时以 locale 为 key 重挂路由子树。
  const locale = useLocaleStore((state) => state.locale)

  return (
    <AppProviders>
      <BrowserRouter>
        <AppRoutes key={locale} />
      </BrowserRouter>
    </AppProviders>
  )
}
