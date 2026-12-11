import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { ToastProvider } from '../components/Toast'
import { TelemetryProvider } from './telemetry'
// 全局 UI 状态（主题/语言）在应用启动时应用一次，避免首帧闪烁。
import './stores/locale'
import './stores/theme'

// 服务端数据统一走 TanStack Query（03 §12.1）：失败重试 1 次，30s 内复用缓存，
// 移动端切回前台不自动刷新（避免打扰投注流程）。
const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: 1,
      staleTime: 30_000,
      refetchOnWindowFocus: false,
    },
  },
})

export function AppProviders({
  children,
  client = queryClient,
}: {
  children: ReactNode
  client?: QueryClient
}) {
  return (
    <QueryClientProvider client={client}>
      <ToastProvider>
        <TelemetryProvider>{children}</TelemetryProvider>
      </ToastProvider>
    </QueryClientProvider>
  )
}
