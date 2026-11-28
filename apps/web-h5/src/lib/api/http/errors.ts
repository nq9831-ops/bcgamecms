// API 错误类型（09 §1.2）：服务端错误包络的客户端表示。
// 支持两种包络形态：标准 {error:{code,message,retryable}, meta:{request_id}}
// 与扁平 {code,message,request_id}；两种都归一为 ApiError，UI 只依赖 code。

export type ApiErrorInit = {
  code: string
  message: string
  status: number
  requestId?: string | null
  retryable?: boolean
  details?: unknown
}

/** 类型化的接口错误：code 稳定可用于逻辑分支，message 仅用于展示/日志。 */
export class ApiError extends Error {
  readonly code: string
  readonly status: number
  readonly requestId: string | null
  readonly retryable: boolean
  readonly details: unknown

  constructor(init: ApiErrorInit) {
    super(init.message)
    this.name = 'ApiError'
    this.code = init.code
    this.status = init.status
    this.requestId = init.requestId ?? null
    this.retryable = init.retryable ?? false
    this.details = init.details
  }

  static is(error: unknown): error is ApiError {
    return error instanceof ApiError
  }
}

/** 超时（客户端 AbortController 触发）：status 0 表示未拿到响应。 */
export function timeoutError(timeoutMs: number): ApiError {
  return new ApiError({
    code: 'TIMEOUT',
    message: `Request timed out after ${timeoutMs}ms`,
    status: 0,
    retryable: true,
  })
}

/** 调用方主动中止（轮询取消/页面卸载），不重试。 */
export function abortedError(): ApiError {
  return new ApiError({ code: 'ABORTED', message: 'Request aborted', status: 0, retryable: false })
}

export function networkError(cause: unknown): ApiError {
  const message = cause instanceof Error ? cause.message : String(cause)
  return new ApiError({ code: 'NETWORK_ERROR', message, status: 0, retryable: true })
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

function readString(source: Record<string, unknown>, key: string): string | undefined {
  const value = source[key]
  return typeof value === 'string' ? value : undefined
}

/**
 * 把错误响应体归一为 ApiError。
 * `fallbackRequestId` 来自响应头 X-Request-Id，包络内 meta.request_id 优先。
 */
export function parseApiError(
  status: number,
  body: unknown,
  fallbackRequestId: string | null = null,
): ApiError {
  if (!isRecord(body)) {
    return new ApiError({
      code: `HTTP_${status}`,
      message: `Request failed with status ${status}`,
      status,
      requestId: fallbackRequestId,
      retryable: status === 429 || status >= 500,
    })
  }

  const nested = isRecord(body.error) ? body.error : null
  const payload = nested ?? body
  const meta = isRecord(body.meta) ? body.meta : null

  const code = readString(payload, 'code') ?? `HTTP_${status}`
  const message = readString(payload, 'message') ?? `Request failed with status ${status}`
  const requestId =
    readString(payload, 'request_id') ?? (meta ? readString(meta, 'request_id') : undefined) ?? fallbackRequestId
  const retryable =
    typeof payload.retryable === 'boolean'
      ? payload.retryable
      : status === 429 || status >= 500

  return new ApiError({
    code,
    message,
    status,
    requestId,
    retryable,
    details: payload.details,
  })
}
