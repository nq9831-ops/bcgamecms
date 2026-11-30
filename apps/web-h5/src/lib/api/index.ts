// 数据层入口：页面只依赖 api.*（03 §12.3），签名由 contract.ts 约束。
// 数据源开关（VITE_USE_MOCK）：
//   - 'false' 关闭 mock → 真实 HTTP（生产构建默认）
//   - 未设置时开发/测试默认 mock：测试走内存 mock，dev 服务经 msw 拦截同一套 HTTP 客户端
import type { ApiClient } from './contract'
import { remoteApi } from './http/endpoints'
import { mockApi } from './mock'

export type * from './types'
export type * from './contract'
export { newIdempotencyKey } from './http/client'

const useMock = (import.meta.env.VITE_USE_MOCK ?? String(import.meta.env.DEV)) !== 'false'

export const api: ApiClient = useMock ? mockApi : remoteApi
