/// <reference types="vite/client" />

// Vite 环境变量（apps/web-h5/.env*）。仅声明本项目读取的键。
interface ImportMetaEnv {
  /** API 基础地址，默认 /v1（09 §1）。 */
  readonly VITE_API_BASE_URL?: string
  /** 是否启用 msw mock：'false' 关闭；未设置时开发环境默认开启。 */
  readonly VITE_USE_MOCK?: string
}
