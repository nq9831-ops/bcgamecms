import http from '@kit.NetworkKit'
import { util } from '@kit.ArkTS'
import {
  parseServerTime,
  SystemMonotonicClock,
  type MonotonicClock,
  type ServerTime,
} from './ServerTime.ets'

export type HttpMethod = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

export interface NativeHttpResponse {
  responseCode: number
  headers: Record<string, string>
  result: string
}

export interface HttpTransport {
  send(
    url: string,
    method: string,
    headers: Record<string, string>,
    body: string,
  ): Promise<NativeHttpResponse>
}

export interface ApiMeta {
  request_id: string
  server_time: string
  next_cursor?: string
  has_more?: boolean
}

export interface ApiSuccessEnvelope<T> {
  data: T
  meta: ApiMeta
}

export interface ApiResult<T> {
  data: T | undefined
  requestId: string
  serverTime: ServerTime | undefined
}

export interface ApiRequestOptions {
  body?: unknown
  idempotencyKey?: string
  operationId?: string
  requestId?: string
  headers?: Record<string, string>
}

export interface ApiClientOptions {
  baseUrl: string
  accessToken?: string
  requestId?: () => string
  clock?: MonotonicClock
  transport?: HttpTransport
}

interface ApiErrorInit {
  code: string
  message: string
  status: number
  requestId?: string | null
  retryable?: boolean
  details?: unknown
}

/** Stable client error. Branch on code/status; message is display-only. */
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
}

const REQUEST_ID_PATTERN = /^[A-Za-z0-9_-]{8,64}$/
const IDEMPOTENCY_EXEMPT_OPERATIONS: string[] = ['login', 'refreshSession', 'logout']

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

function readString(source: Record<string, unknown>, key: string): string | undefined {
  const value = source[key]
  return typeof value === 'string' ? value : undefined
}

function assertRequestId(requestId: string): void {
  if (!REQUEST_ID_PATTERN.test(requestId)) {
    throw new TypeError('Request id must contain 8-64 letters, digits, underscores or hyphens')
  }
}

function assertIdempotencyKey(idempotencyKey: string): void {
  if (
    idempotencyKey.length === 0 ||
    idempotencyKey.length > 255 ||
    idempotencyKey.trim() !== idempotencyKey ||
    /[\u0000-\u001F\u007F]/.test(idempotencyKey)
  ) {
    throw new TypeError('Idempotency key must be non-empty, trimmed and contain no control characters')
  }
}

/** Builds transport headers using the shared idempotency exception table. */
export function buildRequestHeaders(
  method: HttpMethod,
  idempotencyKey?: string,
  requestId?: string,
  operationId?: string,
): Record<string, string> {
  const isMutation = method !== 'GET'
  const isExempt = operationId !== undefined && IDEMPOTENCY_EXEMPT_OPERATIONS.indexOf(operationId) >= 0
  if (isMutation && !isExempt) {
    if (idempotencyKey === undefined) {
      throw new TypeError('Idempotency key is required for mutating requests')
    }
    assertIdempotencyKey(idempotencyKey)
  }

  const traceId = requestId ?? util.generateRandomUUID()
  assertRequestId(traceId)
  const headers: Record<string, string> = { 'X-Request-Id': traceId }
  if (isMutation && !isExempt && idempotencyKey !== undefined) {
    headers['Idempotency-Key'] = idempotencyKey
  }
  return headers
}

/** Normalizes the current Go flat envelope and the historical nested H5 envelope. */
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

  const payload = isRecord(body.error) ? body.error : body
  const meta = isRecord(body.meta) ? body.meta : undefined
  const code = readString(payload, 'code') ?? `HTTP_${status}`
  const message = readString(payload, 'message') ?? `Request failed with status ${status}`
  const requestId = readString(payload, 'request_id')
    ?? (meta !== undefined ? readString(meta, 'request_id') : undefined)
    ?? fallbackRequestId
  const retryable = typeof payload.retryable === 'boolean'
    ? payload.retryable as boolean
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

function headerValue(headers: Record<string, string>, name: string): string | undefined {
  const expected = name.toLowerCase()
  for (const key of Object.keys(headers)) {
    if (key.toLowerCase() === expected) {
      return headers[key]
    }
  }
  return undefined
}

function parseJson(value: string): unknown {
  try {
    return JSON.parse(value)
  } catch (_error) {
    return value
  }
}

function nativeMethod(method: HttpMethod): http.RequestMethod {
  switch (method) {
    case 'POST':
      return http.RequestMethod.POST
    case 'PUT':
      return http.RequestMethod.PUT
    case 'PATCH':
      return http.RequestMethod.PATCH
    case 'DELETE':
      return http.RequestMethod.DELETE
    default:
      return http.RequestMethod.GET
  }
}

/** Production ArkTS HTTP transport. No embedded credentials or production endpoint. */
export class NativeHttpTransport implements HttpTransport {
  async send(
    url: string,
    method: string,
    headers: Record<string, string>,
    body: string,
  ): Promise<NativeHttpResponse> {
    const request = http.createHttp()
    const requestMethod = nativeMethod(method as HttpMethod)
    return new Promise<NativeHttpResponse>((resolve, reject) => {
      request.request(url, {
        method: requestMethod,
        header: headers,
        extraData: body,
        connectTimeout: 10_000,
        readTimeout: 15_000,
        expectDataType: http.HttpDataType.STRING,
      }, (error: BusinessError, response: http.HttpResponse) => {
        if (error !== undefined) {
          reject(new Error('Native HTTP request failed'))
          return
        }
        resolve({
          responseCode: response.responseCode,
          headers: response.headers,
          result: response.result as string,
        })
      })
    })
  }
}

/**
 * Small native client for the shared envelope. Mutating callers own and reuse
 * their idempotency key; the transport deliberately performs no hidden retries.
 */
export class ApiClient {
  private readonly baseUrl: string
  private readonly accessToken: string | undefined
  private readonly requestIdFactory: () => string
  private readonly clock: MonotonicClock
  private readonly transport: HttpTransport

  constructor(options: ApiClientOptions) {
    const normalizedBase = options.baseUrl.replace(/\/+$/, '')
    if (!normalizedBase.startsWith('https://') || normalizedBase.length <= 'https://'.length) {
      throw new TypeError('API base URL must use HTTPS')
    }
    this.baseUrl = normalizedBase
    this.accessToken = options.accessToken
    this.requestIdFactory = options.requestId ?? (() => util.generateRandomUUID())
    this.clock = options.clock ?? new SystemMonotonicClock()
    this.transport = options.transport ?? new NativeHttpTransport()
  }

  async request<T>(path: string, method: HttpMethod = 'GET', options: ApiRequestOptions = {}): Promise<ApiResult<T>> {
    if (!path.startsWith('/') || path.startsWith('//') || /[\u0000-\u001F\u007F]/.test(path)) {
      throw new TypeError('API path must be an absolute same-origin path')
    }
    const requestId = options.requestId ?? this.requestIdFactory()
    const headers = buildRequestHeaders(method, options.idempotencyKey, requestId, options.operationId)
    headers['Accept'] = 'application/json'
    headers['Content-Type'] = 'application/json'
    if (this.accessToken !== undefined && this.accessToken.length > 0) {
      headers['Authorization'] = `Bearer ${this.accessToken}`
    }
    if (options.headers !== undefined) {
      for (const key of Object.keys(options.headers)) {
        if (
          key.toLowerCase() !== 'authorization' &&
          key.toLowerCase() !== 'x-request-id' &&
          key.toLowerCase() !== 'idempotency-key'
        ) {
          headers[key] = options.headers[key]
        }
      }
    }
    const body = options.body === undefined ? '' : JSON.stringify(options.body)

    let response: NativeHttpResponse
    try {
      response = await this.transport.send(`${this.baseUrl}${path}`, method, headers, body)
    } catch (_error) {
      throw new ApiError({
        code: 'NETWORK_ERROR',
        message: 'Network request failed; retry the same operation with the same idempotency key',
        status: 0,
        requestId,
        retryable: true,
      })
    }

    const responseRequestId = headerValue(response.headers, 'X-Request-Id') ?? requestId
    if (response.responseCode < 200 || response.responseCode >= 300) {
      throw parseApiError(response.responseCode, parseJson(response.result), responseRequestId)
    }
    if (response.responseCode === 204) {
      return { data: undefined, requestId: responseRequestId, serverTime: undefined }
    }

    const parsed = parseJson(response.result)
    if (!isRecord(parsed) || !isRecord(parsed.meta)) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response did not contain the shared success envelope',
        status: response.responseCode,
        requestId: responseRequestId,
        retryable: false,
      })
    }
    const serverTimeValue = readString(parsed.meta, 'server_time')
    const metaRequestId = readString(parsed.meta, 'request_id')
    if (serverTimeValue === undefined) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response did not contain authoritative server time',
        status: response.responseCode,
        requestId: metaRequestId ?? responseRequestId,
        retryable: false,
      })
    }

    let serverTime: ServerTime
    try {
      serverTime = parseServerTime(
        serverTimeValue,
        this.clock.wallNowMs(),
        this.clock.monotonicNowMs(),
      )
    } catch (_error) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response contained invalid authoritative server time',
        status: response.responseCode,
        requestId: metaRequestId ?? responseRequestId,
        retryable: false,
      })
    }

    return {
      data: parsed.data as T,
      requestId: metaRequestId ?? responseRequestId,
      serverTime,
    }
  }
}
