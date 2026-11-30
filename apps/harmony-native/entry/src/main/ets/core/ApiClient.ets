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

export interface NativeHttpPayload {
  responseCode: number
  headers: Record<string, string>
  result: Object | undefined
}

export type NativeHttpCallback = (
  error: Object | undefined,
  response: NativeHttpPayload | undefined,
) => void

export interface NativeHttpRequest {
  request(
    url: string,
    options: http.HttpRequestOptions,
    callback: NativeHttpCallback,
  ): void
  destroy(): void
}

export interface HttpTransport {
  send(
    url: string,
    method: HttpMethod,
    headers: Record<string, string>,
    body: string,
  ): Promise<NativeHttpResponse>
}

export interface ApiMeta {
  request_id: string
  server_time: string
  next_cursor?: string | null
  has_more?: boolean
}

export interface ApiSuccessEnvelope<T extends Object> {
  data: T
  meta: ApiMeta
}

export interface ApiResult<T extends Object> {
  data: T | undefined
  meta?: ApiMeta
  requestId: string
  serverTime: ServerTime | undefined
}

export type ApiDataValidator<T extends Object> = (value: Object) => T

export interface ApiRequestOptions<T extends Object> {
  body?: Object
  validateData: ApiDataValidator<T>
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
  details?: Object | null
  retryAfterSeconds?: number
  rateLimitLimit?: number
  rateLimitRemaining?: number
  rateLimitReset?: number
}

/** Stable client error. Branch on code/status; message is display-only. */
export class ApiError extends Error {
  readonly code: string
  readonly status: number
  readonly requestId: string | null
  readonly retryable: boolean
  readonly details: Object | null | undefined
  readonly retryAfterSeconds: number | undefined
  readonly rateLimitLimit: number | undefined
  readonly rateLimitRemaining: number | undefined
  readonly rateLimitReset: number | undefined

  constructor(init: ApiErrorInit) {
    super(init.message)
    this.name = 'ApiError'
    this.code = init.code
    this.status = init.status
    this.requestId = init.requestId ?? null
    this.retryable = init.retryable ?? false
    this.details = init.details
    this.retryAfterSeconds = init.retryAfterSeconds
    this.rateLimitLimit = init.rateLimitLimit
    this.rateLimitRemaining = init.rateLimitRemaining
    this.rateLimitReset = init.rateLimitReset
  }
}

const REQUEST_ID_PATTERN = /^[A-Za-z0-9_-]{8,64}$/
const IDEMPOTENCY_EXEMPT_OPERATIONS: string[] = ['login', 'refreshSession', 'logout']

function isRecord(value: Object | null | undefined): boolean {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function readString(source: Record<string, Object>, key: string): string | undefined {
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

function isValidPort(port: string): boolean {
  if (!/^\d+$/.test(port)) return false
  const value = Number(port)
  return Number.isSafeInteger(value) && value > 0 && value <= 65_535
}

function isValidHost(host: string): boolean {
  if (host.length === 0 || host.length > 253) return false
  const withoutTrailingDot = host.endsWith('.') ? host.slice(0, -1) : host
  if (withoutTrailingDot.length === 0) return false
  return withoutTrailingDot.split('.').every((label) =>
    /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/.test(label)
  )
}

function isValidIPv4Host(host: string): boolean {
  const parts = host.split('.')
  return parts.length === 4 && parts.every((part) =>
    /^(?:0|[1-9][0-9]{0,2})$/.test(part) && Number(part) <= 255
  )
}

function isValidIPv6Host(host: string): boolean {
  if (host.length === 0 || !host.includes(':') || !/^[0-9A-Fa-f:.]+$/.test(host)) {
    return false
  }

  let normalized = host
  const lastColon = normalized.lastIndexOf(':')
  const tail = normalized.slice(lastColon + 1)
  if (tail.includes('.')) {
    if (!isValidIPv4Host(tail)) return false
    normalized = `${normalized.slice(0, lastColon + 1)}0:0`
  }

  const compression = normalized.indexOf('::')
  if (compression >= 0 && normalized.indexOf('::', compression + 2) >= 0) {
    return false
  }
  const left = compression >= 0 ? normalized.slice(0, compression) : normalized
  const right = compression >= 0 ? normalized.slice(compression + 2) : ''
  const leftGroups = left.length === 0 ? [] : left.split(':')
  const rightGroups = right.length === 0 ? [] : right.split(':')
  if ([...leftGroups, ...rightGroups].some((group) => !/^[0-9A-Fa-f]{1,4}$/.test(group))) {
    return false
  }
  return compression >= 0
    ? leftGroups.length + rightGroups.length < 8
    : leftGroups.length === 8
}

function normalizeBaseUrl(value: string): string {
  const baseUrl = value.trim()
  if (!/^https:\/\//i.test(baseUrl)) {
    throw new TypeError('API base URL must use HTTPS')
  }

  const remainder = baseUrl.slice('https://'.length)
  if (remainder.includes('?') || remainder.includes('#')) {
    throw new TypeError('API base URL must not contain a query or fragment')
  }
  if (/[\u0000-\u0020\u007F\\]/.test(remainder)) {
    throw new TypeError('API base URL must not contain whitespace or backslashes')
  }

  const pathStart = remainder.indexOf('/')
  const authority = pathStart < 0 ? remainder : remainder.slice(0, pathStart)
  if (authority.includes('@')) {
    throw new TypeError('API base URL must not contain credentials')
  }

  let port: string | undefined
  if (authority.startsWith('[')) {
    const bracket = authority.indexOf(']')
    if (bracket < 0 || !isValidIPv6Host(authority.slice(1, bracket))) {
      throw new TypeError('API base URL must include a valid host')
    }
    const suffix = authority.slice(bracket + 1)
    if (suffix.length > 0) {
      if (!suffix.startsWith(':')) {
        throw new TypeError('API base URL must include a valid host')
      }
      port = suffix.slice(1)
    }
  } else {
    if (authority.includes('[') || authority.includes(']')) {
      throw new TypeError('API base URL must include a valid host')
    }
    const colon = authority.lastIndexOf(':')
    if (colon >= 0) {
      port = authority.slice(colon + 1)
      if (authority.slice(0, colon).includes(':')) {
        throw new TypeError('API base URL must include a valid host')
      }
    }
    const host = colon >= 0 ? authority.slice(0, colon) : authority
    const normalizedHost = host.endsWith('.') ? host.slice(0, -1) : host
    if (
      !isValidHost(host) ||
      (/^\d+(?:\.\d+)+$/.test(normalizedHost) && !isValidIPv4Host(normalizedHost))
    ) {
      throw new TypeError('API base URL must include a valid host')
    }
  }

  if (port !== undefined && !isValidPort(port)) {
    throw new TypeError('API base URL must include a valid port')
  }
  return baseUrl.replace(/\/+$/, '')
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
  body: Object | null,
  fallbackRequestId: string | null = null,
  headers?: Record<string, string>,
): ApiError {
  const rateLimit = rateLimitMetadata(status, headers)
  if (!isRecord(body)) {
    return new ApiError({
      code: `HTTP_${status}`,
      message: `Request failed with status ${status}`,
      status,
      requestId: fallbackRequestId,
      retryable: status === 429 || status >= 500,
      retryAfterSeconds: rateLimit.retryAfterSeconds,
      rateLimitLimit: rateLimit.rateLimitLimit,
      rateLimitRemaining: rateLimit.rateLimitRemaining,
      rateLimitReset: rateLimit.rateLimitReset,
    })
  }

  const bodyRecord = body as Record<string, Object>
  const errorValue = bodyRecord['error']
  const payload = (isRecord(errorValue) ? errorValue : bodyRecord) as Record<string, Object>
  const metaValue = bodyRecord['meta']
  const meta = isRecord(metaValue) ? metaValue as Record<string, Object> : undefined
  const code = readString(payload, 'code') ?? `HTTP_${status}`
  const message = readString(payload, 'message') ?? `Request failed with status ${status}`
  const requestId = readString(payload, 'request_id')
    ?? (meta !== undefined ? readString(meta, 'request_id') : undefined)
    ?? fallbackRequestId
  const retryableValue = payload['retryable']
  const retryable = typeof retryableValue === 'boolean'
    ? retryableValue
    : status === 429 || status >= 500

  return new ApiError({
    code,
    message,
    status,
    requestId,
    retryable,
    details: payload['details'],
    retryAfterSeconds: rateLimit.retryAfterSeconds,
    rateLimitLimit: rateLimit.rateLimitLimit,
    rateLimitRemaining: rateLimit.rateLimitRemaining,
    rateLimitReset: rateLimit.rateLimitReset,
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

interface RateLimitMetadata {
  retryAfterSeconds?: number
  rateLimitLimit?: number
  rateLimitRemaining?: number
  rateLimitReset?: number
}

function headerInteger(
  headers: Record<string, string> | undefined,
  name: string,
  minimum: number,
): number | undefined {
  if (headers === undefined) return undefined
  const value = headerValue(headers, name)?.trim()
  if (value === undefined || !/^\d+$/.test(value)) return undefined
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed >= minimum ? parsed : undefined
}

function rateLimitMetadata(
  status: number,
  headers: Record<string, string> | undefined,
): RateLimitMetadata {
  if (status !== 429) return {}
  return {
    retryAfterSeconds: headerInteger(headers, 'Retry-After', 0),
    rateLimitLimit: headerInteger(headers, 'X-RateLimit-Limit', 1),
    rateLimitRemaining: headerInteger(headers, 'X-RateLimit-Remaining', 0),
    rateLimitReset: headerInteger(headers, 'X-RateLimit-Reset', 0),
  }
}

function parseJson(value: string): Object | null {
  try {
    const parsed: Object | null = JSON.parse(value)
    return parsed
  } catch (_error) {
    return value
  }
}

interface PaginationMetadata {
  nextCursor: string | null | undefined
  hasMore: boolean | undefined
}

function parsePaginationMetadata(meta: Record<string, Object>): PaginationMetadata {
  const cursorValue = meta['next_cursor']
  let nextCursor: string | null | undefined
  if (cursorValue === undefined) {
    nextCursor = undefined
  } else if (cursorValue === null) {
    nextCursor = null
  } else if (typeof cursorValue === 'string' && cursorValue.length <= 128) {
    nextCursor = cursorValue
  } else {
    throw new TypeError('Invalid next cursor')
  }

  const hasMoreValue = meta['has_more']
  let hasMore: boolean | undefined
  if (hasMoreValue === undefined) {
    hasMore = undefined
  } else if (typeof hasMoreValue === 'boolean') {
    hasMore = hasMoreValue
  } else {
    throw new TypeError('Invalid has-more flag')
  }
  if (hasMore === true && (typeof nextCursor !== 'string' || nextCursor.length === 0)) {
    throw new TypeError('More pages require a cursor')
  }
  if (hasMore === false && typeof nextCursor === 'string' && nextCursor.length > 0) {
    throw new TypeError('Final page cannot have a next cursor')
  }
  return { nextCursor, hasMore }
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

function normalizeResponseHeaders(value: Object | undefined): Record<string, string> {
  if (value === undefined) return {}
  if (!isRecord(value)) {
    throw new TypeError('Native HTTP response headers must be an object')
  }
  const source = value as Record<string, Object>
  const headers: Record<string, string> = {}
  for (const key of Object.keys(source)) {
    const headerValue = source[key]
    if (typeof headerValue !== 'string') {
      throw new TypeError('Native HTTP response header values must be strings')
    }
    headers[key] = headerValue
  }
  return headers
}

/** Adapts the NetworkKit response field shape before it crosses the transport boundary. */
export function adaptNetworkKitResponse(response: http.HttpResponse): NativeHttpPayload {
  return {
    responseCode: response.responseCode,
    headers: normalizeResponseHeaders(response.header),
    result: response.result,
  }
}

class NetworkKitHttpRequest implements NativeHttpRequest {
  private readonly request: http.HttpRequest

  constructor(request: http.HttpRequest) {
    this.request = request
  }

  request(
    url: string,
    options: http.HttpRequestOptions,
    callback: NativeHttpCallback,
  ): void {
    this.request.request(url, options, (error: BusinessError, response: http.HttpResponse) => {
      if (response === undefined) {
        callback(error, undefined)
        return
      }
      let payload: NativeHttpPayload
      try {
        payload = adaptNetworkKitResponse(response)
      } catch (_error) {
        callback(new Error('Native HTTP request failed'), undefined)
        return
      }
      callback(error, payload)
    })
  }

  destroy(): void {
    this.request.destroy()
  }
}

/** Production ArkTS HTTP transport. No embedded credentials or production endpoint. */
export class NativeHttpTransport implements HttpTransport {
  private readonly requestFactory: () => NativeHttpRequest

  constructor(requestFactory: () => NativeHttpRequest = () => new NetworkKitHttpRequest(http.createHttp())) {
    this.requestFactory = requestFactory
  }

  async send(
    url: string,
    method: HttpMethod,
    headers: Record<string, string>,
    body: string,
  ): Promise<NativeHttpResponse> {
    let request: NativeHttpRequest
    try {
      request = this.requestFactory()
    } catch (_error) {
      throw new Error('Native HTTP request failed')
    }
    const requestMethod = nativeMethod(method)
    return new Promise<NativeHttpResponse>((resolve, reject) => {
      let settled = false
      const finish = (error: Error | undefined, response: NativeHttpResponse | undefined): void => {
        if (settled) return
        settled = true
        try {
          request.destroy()
        } catch (_destroyError) {
          if (error === undefined) {
            error = new Error('Native HTTP request failed')
          }
        }
        if (error !== undefined) {
          reject(error)
        } else if (response !== undefined) {
          resolve(response)
        } else {
          reject(new Error('Native HTTP request failed'))
        }
      }
      const complete = (error: Object | undefined, response: NativeHttpPayload | undefined): void => {
        try {
          if (error !== undefined || response === undefined || typeof response.result !== 'string') {
            finish(new Error('Native HTTP request failed'), undefined)
            return
          }
          finish(undefined, {
            responseCode: response.responseCode,
            headers: response.headers,
            result: response.result,
          })
        } catch (_error) {
          finish(new Error('Native HTTP request failed'), undefined)
        }
      }
      try {
        request.request(url, {
          method: requestMethod,
          header: headers,
          extraData: body,
          connectTimeout: 10_000,
          readTimeout: 15_000,
          expectDataType: http.HttpDataType.STRING,
        }, complete)
      } catch (_error) {
        finish(new Error('Native HTTP request failed'), undefined)
      }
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
    this.baseUrl = normalizeBaseUrl(options.baseUrl)
    this.accessToken = options.accessToken
    this.requestIdFactory = options.requestId ?? (() => util.generateRandomUUID())
    this.clock = options.clock ?? new SystemMonotonicClock()
    this.transport = options.transport ?? new NativeHttpTransport()
  }

  async request<T extends Object>(
    path: string,
    method: HttpMethod,
    options: ApiRequestOptions<T>,
  ): Promise<ApiResult<T>> {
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
    let body = ''
    if (options.body !== undefined) {
      const serialized = JSON.stringify(options.body)
      if (serialized === undefined) {
        throw new TypeError('API request body must be JSON serializable')
      }
      body = serialized
    }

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
      throw parseApiError(
        response.responseCode,
        parseJson(response.result),
        responseRequestId,
        response.headers,
      )
    }
    if (response.responseCode === 204) {
      return { data: undefined, requestId: responseRequestId, serverTime: undefined }
    }

    const parsed = parseJson(response.result)
    if (!isRecord(parsed)) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response did not contain the shared success envelope',
        status: response.responseCode,
        requestId: responseRequestId,
        retryable: false,
      })
    }
    const envelope = parsed as Record<string, Object>
    const metaValue = envelope['meta']
    if (!isRecord(metaValue)) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response did not contain the shared success envelope',
        status: response.responseCode,
        requestId: responseRequestId,
        retryable: false,
      })
    }
    const meta = metaValue as Record<string, Object>
    const serverTimeValue = readString(meta, 'server_time')
    const metaRequestId = readString(meta, 'request_id')
    let pagination: PaginationMetadata
    try {
      pagination = parsePaginationMetadata(meta)
    } catch (_error) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response contained invalid pagination metadata',
        status: response.responseCode,
        requestId: metaRequestId ?? responseRequestId,
        retryable: false,
      })
    }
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

    const dataValue = envelope['data']
    if (dataValue === undefined || dataValue === null) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response did not contain response data',
        status: response.responseCode,
        requestId: metaRequestId ?? responseRequestId,
        retryable: false,
      })
    }
    let data: T
    try {
      data = options.validateData(dataValue)
    } catch (_error) {
      throw new ApiError({
        code: 'INVALID_RESPONSE',
        message: 'API response data did not match the requested DTO',
        status: response.responseCode,
        requestId: metaRequestId ?? responseRequestId,
        retryable: false,
      })
    }

    return {
      data,
      meta: {
        request_id: metaRequestId ?? responseRequestId,
        server_time: serverTimeValue,
        next_cursor: pagination.nextCursor,
        has_more: pagination.hasMore,
      },
      requestId: metaRequestId ?? responseRequestId,
      serverTime,
    }
  }
}
