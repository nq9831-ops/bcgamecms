/// <reference types="vite/client" />

// Vite 环境变量（apps/web-h5/.env*）。仅声明本项目读取的键。
interface ImportMetaEnv {
  /** API 基础地址，默认 /v1（09 §1）。 */
  readonly VITE_API_BASE_URL?: string
  /** 是否启用 msw mock：'false' 关闭；未设置时开发环境默认开启。 */
  readonly VITE_USE_MOCK?: string
  /** 大厅 Banner 数据源：仅 'cms' 开启灰度，默认走 /banners。 */
  readonly VITE_LOBBY_BANNER_SOURCE?: string
  /** 是否启用 H5 埋点：仅 'true' 开启；默认关闭（公网 ingest 路由未挂，见路线图 §22）。 */
  readonly VITE_TELEMETRY_ENABLED?: string
  /** 埋点上报地址，默认 /v1/telemetry/events。 */
  readonly VITE_TELEMETRY_ENDPOINT?: string
}
