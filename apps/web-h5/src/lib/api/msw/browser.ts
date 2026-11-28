// msw 浏览器 worker：`pnpm dev` 且 VITE_USE_MOCK 未关闭时启动，离线开发走同一套 HTTP 客户端。
// 需要 public/mockServiceWorker.js（msw init 生成）。
import { setupWorker } from 'msw/browser'
import { handlers } from './handlers'

export const worker = setupWorker(...handlers)

export async function startMockWorker(): Promise<void> {
  await worker.start({
    onUnhandledFrame: 'bypass',
    quiet: true,
    serviceWorker: { url: '/mockServiceWorker.js' },
  })
}
