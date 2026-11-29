import '../styles/tokens.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import App from './App'
import { registerServiceWorker } from '../lib/pwa/registerServiceWorker'

async function bootstrap() {
  registerServiceWorker()

  // 离线开发：VITE_USE_MOCK 未显式关闭时启用 msw 拦截 /v1/*（生产构建不包含该分支）。
  if (import.meta.env.DEV && (import.meta.env.VITE_USE_MOCK ?? 'true') !== 'false') {
    const { startMockWorker } = await import('../lib/api/msw/browser')
    await startMockWorker()
  }

  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>,
  )
}

void bootstrap()
