import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import App from './App'
import './styles.css'

const mockSetting = import.meta.env.VITE_ADMIN_USE_MOCK
const useMock = mockSetting === undefined ? import.meta.env.DEV : mockSetting !== 'false'

async function start() {
  if (useMock) {
    const { worker } = await import('./mocks/browser')
    await Promise.race([
      worker.start({ quiet: true }).catch(() => undefined),
      new Promise((resolve) => setTimeout(resolve, 1500)),
    ])
  }
  createRoot(document.getElementById('root')!).render(<StrictMode><App /></StrictMode>)
}

void start()
