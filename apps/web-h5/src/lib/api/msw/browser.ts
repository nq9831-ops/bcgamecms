// msw 浏览器 worker：开发模式由 VITE_ENABLE_MSW 或默认 mock 模式启动，支持 remoteApi 联调。
// 需要 public/mockServiceWorker.js（msw init 生成）。
import { setupWorker } from 'msw/browser'
import { mockWorkerOptions } from './config'
import { handlers } from './handlers'

export const worker = setupWorker(...handlers)

export async function startMockWorker(): Promise<void> {
  await worker.start(mockWorkerOptions)
}
