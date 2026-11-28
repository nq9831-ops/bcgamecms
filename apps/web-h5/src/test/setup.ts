import '@testing-library/jest-dom/vitest'
import { vi } from 'vitest'

// 测试内的 API 请求一律走 msw：Node fetch 不接受相对地址，注入绝对 baseURL。
// 页面组件测试仍使用内存 mock（api 层按 VITE_USE_MOCK 选择来源）。
vi.stubEnv('VITE_API_BASE_URL', 'http://api.test/v1')
