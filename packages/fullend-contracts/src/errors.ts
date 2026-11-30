export type ApiErrorInit = Readonly<{
  code: string
  message: string
  status: number
  requestId?: string | null
  retryable?: boolean
  retryAfterMs?: number | null
  details?: unknown
}>

/** Stable client error. Branch on code/status; message is display-only. */
export class ApiError extends Error {
  readonly code: string
  readonly status: number
  readonly requestId: string | null
  readonly retryable: boolean
  readonly retryAfterMs: number | null
  readonly details: unknown

  constructor(init: ApiErrorInit) {
    super(init.message)
    this.name = 'ApiError'
    this.code = init.code
    this.status = init.status
    this.requestId = init.requestId ?? null
    this.retryable = init.retryable ?? false
    this.retryAfterMs = init.retryAfterMs ?? null
    this.details = init.details
  }

  static is(error: unknown): error is ApiError {
    return error instanceof ApiError
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

function readString(source: Record<string, unknown>, key: string): string | undefined {
  const value = source[key]
  return typeof value === 'string' ? value : undefined
}

/** Normalizes the current flat Go envelope and the historical nested H5 envelope. */
export function parseApiError(
  status: number,
  body: unknown,
  fallbackRequestId: string | null = null,
  retryAfterMs: number | null = null,
): ApiError {
  if (!isRecord(body)) {
    return new ApiError({
      code: `HTTP_${status}`,
      message: `Request failed with status ${status}`,
      status,
      requestId: fallbackRequestId,
      retryable: status === 429 || status >= 500,
      retryAfterMs,
    })
  }

  const nested = isRecord(body.error) ? body.error : null
  const payload = nested ?? body
  const meta = isRecord(body.meta) ? body.meta : null
  const code = readString(payload, 'code') ?? `HTTP_${status}`
  const message = readString(payload, 'message') ?? `Request failed with status ${status}`
  const requestId = readString(payload, 'request_id')
    ?? (meta ? readString(meta, 'request_id') : undefined)
    ?? fallbackRequestId
  const retryable = typeof payload.retryable === 'boolean'
    ? payload.retryable
    : status === 429 || status >= 500

  return new ApiError({
    code,
    message,
    status,
    requestId,
    retryable,
    retryAfterMs,
    details: payload.details,
  })
}
