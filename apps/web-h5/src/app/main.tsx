import '../styles/tokens.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import App from './App'
import { shouldStartMockWorker } from '../lib/api/msw/config'

async function bootstrap() {
  // MSW 开关独立于数据源：remoteApi 也可经 worker 验证完整 HTTP 链路。
  if (shouldStartMockWorker({
    dev: import.meta.env.DEV,
    useMock: import.meta.env.VITE_USE_MOCK,
    enableMsw: import.meta.env.VITE_ENABLE_MSW,
  })) {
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
