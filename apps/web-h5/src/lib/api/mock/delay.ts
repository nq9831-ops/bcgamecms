// 「示例数据」辅助：统一模拟网络延迟（约 200ms），第二波替换真实请求时删除。

export const MOCK_LATENCY_MS = 200

export function mockResolve<T>(value: T, ms = MOCK_LATENCY_MS): Promise<T> {
  return new Promise((resolve) => {
    setTimeout(() => resolve(value), ms)
  })
}
