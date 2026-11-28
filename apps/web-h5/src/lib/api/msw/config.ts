export type MockWorkerEnv = {
  dev: boolean
  useMock?: string
  enableMsw?: string
}

export function shouldStartMockWorker({ dev, useMock, enableMsw }: MockWorkerEnv): boolean {
  return dev && (enableMsw === 'true' || (useMock ?? 'true') !== 'false')
}

export const mockWorkerOptions = {
  onUnhandledFrame: 'error' as const,
  quiet: true,
  serviceWorker: { url: '/mockServiceWorker.js' },
}
