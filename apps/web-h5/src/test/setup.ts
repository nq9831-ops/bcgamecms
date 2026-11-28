import '@testing-library/jest-dom/vitest'
import { vi } from 'vitest'

// React 19 需显式声明 act 环境，否则 renderHook/zustand 用例会刷告警（基线缺陷，小修）。
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// 测试内的 API 请求一律走 msw：Node fetch 不接受相对地址，注入绝对 baseURL。
// 页面组件测试仍使用内存 mock（api 层按 VITE_USE_MOCK 选择来源）。
vi.stubEnv('VITE_API_BASE_URL', 'http://api.test/v1')
