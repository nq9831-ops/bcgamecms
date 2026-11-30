// fetch 封装（W10 交付物 1）：baseURL 环境变量、Bearer 注入、错误包络解析、超时与有限重试。
// 页面不直接 import 本模块，统一经 src/lib/api 的 api.* 调用。
import { buildRequestHeaders, createRequestId as createSharedRequestId } from '@bcgame/fullend-contracts'
import { ApiError, abortedError, networkError, parseApiError, timeoutError } from './errors'
import { getAccessToken, getRefreshToken, setSessionTokens, clearSession } from './token'

export type HttpMethod = 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'

export const DEFAULT_TIMEOUT_MS = 10_000
/** 默认重试 1 次（共 2 次尝试），指数退避。 */
export const DEFAULT_RETRIES = 1
const RETRY_BASE_DELAY_MS = 300

export type QueryValue = string | number | boolean | null | undefined

export type RequestOptions = {
  method?: HttpMethod
  /** 以 / 开头的路径，拼在 baseURL 之后（如 '/bets'）。 */
  path: string
  query?: Record<string, QueryValue>
  body?: unknown
  idempotencyKey?: string
  signal?: AbortSignal
  timeoutMs?: number
  retries?: number
  headers?: Record<string, string>
  refresh?: boolean
}

export type ApiMeta = {
  requestId: string | null
  nextCursor: string | null
  hasMore: boolean
  serverTime: string | null
}

export type ApiResult<T> = {
  data: T
  meta: ApiMeta
}

/**
 * baseURL 取值顺序：VITE_API_BASE_URL → '/v1'（09 §1 版本前缀）。
 * 测试环境通过 setup.ts 注入绝对地址（Node fetch 不接受相对 URL）。
 */
export function apiBaseUrl(): string {
  const configured = import.meta.env.VITE_API_BASE_URL
  const base = configured && configured.trim() !== '' ? configured.trim() : '/v1'
  return base.replace(/\/+$/, '')
}

let refreshInFlight: Promise<RefreshResult> | null = null

export type RefreshResult = 'refreshed' | 'invalid' | 'unavailable'

export async function refreshAccessToken(): Promise<boolean> {
  return (await refreshAccessTokenDetailed()) === 'refreshed'
}

async function refreshAccessTokenDetailed(): Promise<RefreshResult> {
  const refreshToken = getRefreshToken()
  if (!refreshToken) return 'invalid'
  if (refreshInFlight) return refreshInFlight
  refreshInFlight = (async () => {
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), DEFAULT_TIMEOUT_MS)
    try {
      const response = await fetch(`${apiBaseUrl()}/auth/refresh`, {
        method: 'POST',
        headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
        body: JSON.stringify({ refresh_token: refreshToken }),
        cache: 'no-store',
        signal: controller.signal,
      })
      if (response.status === 401) {
        if (getRefreshToken() === refreshToken) clearSession()
        return 'invalid'
      }
      if (!response.ok) return 'unavailable'
      const body = (await response.json()) as {
        data?: { access_token?: string; refresh_token?: string }
        access_token?: string
        refresh_token?: string
      }
      const data = body.data ?? body
      if (!data.access_token || !data.refresh_token) return 'unavailable'
      if (getRefreshToken() !== refreshToken) return 'unavailable'
      setSessionTokens(data.access_token, data.refresh_token)
      return 'refreshed'
    } catch {
      return 'unavailable'
    } finally {
      clearTimeout(timer)
      refreshInFlight = null
    }
  })()
  return refreshInFlight
}

function buildUrl(path: string, query: RequestOptions['query']): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value === undefined || value === null || value === '') continue
    params.append(key, String(value))
  }
  const search = params.toString()
  return `${apiBaseUrl()}${path}${search ? `?${search}` : ''}`
}

function createRequestId(): string {
  return createSharedRequestId(() => {
    const cryptoApi = globalThis.crypto
    if (cryptoApi && typeof cryptoApi.randomUUID === 'function') return cryptoApi.randomUUID()
    return `req-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
  })
}

export function newIdempotencyKey(): string {
  return createRequestId()
}

function idempotencyExemptOperation(path: string): string | undefined {
  if (path === '/auth/login') return 'login'
  if (path === '/auth/refresh') return 'refreshSession'
  if (path === '/auth/logout') return 'logout'
  return undefined
}

function buildHeaders(options: RequestOptions, method: HttpMethod, requestId: string): Record<string, string> {
  const operationId = idempotencyExemptOperation(options.path)
  const idempotencyKey = operationId === undefined && method !== 'GET'
    ? options.idempotencyKey ?? newIdempotencyKey()
    : undefined
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...options.headers,
    ...buildRequestHeaders(method, idempotencyKey, requestId, operationId),
  }
  if (options.body !== undefined && !(options.body instanceof FormData)) {
    headers['Content-Type'] = 'application/json'
  }
  const token = getAccessToken()
  if (token) headers.Authorization = `Bearer ${token}`
  return headers
}

async function readJson(response: Response): Promise<unknown> {
  if (response.status === 204) return null
  const text = await response.text()
  if (text.trim() === '') return null
  try {
    return JSON.parse(text) as unknown
  } catch {
    return text
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

function retryAfterMs(response: Response): number | null {
  const raw = response.headers.get('Retry-After')
  if (!raw) return null
  const seconds = Number(raw)
  if (Number.isFinite(seconds) && seconds >= 0) return Math.ceil(seconds * 1_000)
  const at = Date.parse(raw)
  return Number.isFinite(at) ? Math.max(0, at - Date.now()) : null
}

/** 成功包络 {data, meta} → data；无包络（裸对象）按 data 处理。 */
function extractData<T>(body: unknown): T {
  if (isRecord(body) && 'data' in body) return body.data as T
  return body as T
}

function extractMeta(body: unknown, fallbackRequestId: string): ApiMeta {
  const meta = isRecord(body) && isRecord(body.meta) ? body.meta : null
  const readString = (key: string): string | null => {
    const value = meta?.[key]
    return typeof value === 'string' ? value : null
  }
  return {
    requestId: readString('request_id') ?? fallbackRequestId,
    nextCursor: readString('next_cursor'),
    hasMore: meta?.has_more === true,
    serverTime: readString('server_time'),
  }
}

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(abortedError())
      return
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    const onAbort = () => {
      clearTimeout(timer)
      reject(abortedError())
    }
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}

async function perform<T>(options: RequestOptions, method: HttpMethod): Promise<ApiResult<T>> {
  const timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS
  const controller = new AbortController()
  const external = options.signal
  let timedOut = false

  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)
  const onExternalAbort = () => controller.abort()
  if (external) {
    if (external.aborted) {
      clearTimeout(timer)
      throw abortedError()
    }
    external.addEventListener('abort', onExternalAbort, { once: true })
  }

  const requestId = createRequestId()
  try {
    const response = await fetch(buildUrl(options.path, options.query), {
      method,
      headers: buildHeaders(options, method, requestId),
      body:
        options.body === undefined
          ? undefined
          : options.body instanceof FormData
            ? options.body
            : JSON.stringify(options.body),
      signal: controller.signal,
    })
    const body = await readJson(response)
    if (!response.ok) {
      throw parseApiError(
        response.status,
        body,
        response.headers.get('X-Request-Id') ?? requestId,
        retryAfterMs(response),
      )
    }
    return { data: extractData<T>(body), meta: extractMeta(body, requestId) }
  } catch (error) {
    if (ApiError.is(error)) throw error
    if (timedOut) throw timeoutError(timeoutMs)
    if (external?.aborted) throw abortedError()
    throw networkError(error)
  } finally {
    clearTimeout(timer)
    external?.removeEventListener('abort', onExternalAbort)
  }
}

/**
 * 发起请求并解包 {data, meta}。
 * 重试策略：仅对「安全」请求重试——GET/HEAD，或携带 Idempotency-Key 的写请求；
 * 指数退避 300ms、600ms…；4xx（除 429）不重试。
 */
export async function apiRequest<T>(options: RequestOptions): Promise<ApiResult<T>> {
  const method = options.method ?? 'GET'
  const retries = Math.max(0, options.retries ?? DEFAULT_RETRIES)
  const attempts = retries + 1
  const retryableMethod = method === 'GET' || options.idempotencyKey !== undefined

  let lastError: ApiError | null = null
  let refreshed = false
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    try {
      return await perform<T>(options, method)
    } catch (error) {
      const apiError = ApiError.is(error) ? error : networkError(error)
      lastError = apiError
      if (!refreshed && options.refresh !== false && apiError.status === 401 && !options.path.startsWith('/auth/')) {
        refreshed = true
        const result = await refreshAccessTokenDetailed()
        if (result === 'refreshed') {
          attempt -= 1
          continue
        }
        if (result === 'invalid' && typeof window !== 'undefined') {
          window.dispatchEvent(new Event('bcgame:unauthorized'))
        }
        throw apiError
      }
      const canRetry =
        retryableMethod && apiError.retryable && attempt < attempts - 1 && !options.signal?.aborted
      if (!canRetry) throw apiError
      const backoffMs = RETRY_BASE_DELAY_MS * 2 ** attempt
      await delay(Math.max(backoffMs, apiError.retryAfterMs ?? 0), options.signal)
    }
  }
  throw lastError ?? networkError('request failed')
}
