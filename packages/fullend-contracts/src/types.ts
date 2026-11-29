/** Currency values currently exposed by the H5 client and gateway. */
export type Currency = 'CNY' | 'USDT' | 'BTC'

/** Integer amount in the currency's smallest unit; never a floating-point major-unit amount. */
export type MoneyMinor = number

export type ClientPlatform = 'web' | 'android' | 'ios' | 'harmony'

export type HttpMethod = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

/** Client-side money representation. */
export type Money = Readonly<{
  amountMinor: MoneyMinor
  currency: Currency
}>

/** JSON wire representation used by the Go gateway. */
export type WireMoney = Readonly<{
  amount_minor: MoneyMinor
  currency: Currency
}>

/** A server-time sample and the offset needed to correct the device clock. */
export type ServerTime = Readonly<{
  serverTimeMs: number
  receivedAtLocalMs: number
  offsetMs: number
}>

export type DeviceCapabilities = Readonly<{
  platform: ClientPlatform
  osVersion: string
  appVersion: string
  deviceId: string
  locale: string
  timeZone: string
  screen: Readonly<{
    widthDp: number
    heightDp: number
    pixelRatio: number
  }>
  safeAreaInsets: Readonly<{
    top: number
    right: number
    bottom: number
    left: number
  }>
  secureStorageAvailable: boolean
  biometricsAvailable: boolean
}>

/** Explicit client bootstrap configuration; API URLs are supplied by the host, never hard-coded here. */
export type FullendConfig = Readonly<{
  apiBaseUrl: string
  tenantId: string
  defaultCurrency: Currency
  locale: string
  device: DeviceCapabilities
  features: Readonly<{
    tableGames: boolean
    slots: boolean
    deposits: boolean
    withdrawals: boolean
    promotions: boolean
    kyc: boolean
  }>
}>

export type ApiMeta = Readonly<{
  request_id: string
  server_time: string
  next_cursor?: string
  has_more?: boolean
}>

export type ApiSuccessEnvelope<T> = Readonly<{
  data: T
  meta: ApiMeta
}>

/** Current Go gateway error envelope. */
export type ApiErrorEnvelope = Readonly<{
  code: string
  message: string
  request_id: string
}>

/** Historical H5 envelope retained for backwards-compatible response parsing. */
export type LegacyApiErrorEnvelope = Readonly<{
  error: Readonly<{
    code: string
    message: string
    retryable?: boolean
    details?: unknown
  }>
  meta?: Readonly<{
    request_id?: string
  }>
}>

const REQUEST_ID_PATTERN = /^[A-Za-z0-9_-]{8,64}$/

function assertRequestId(requestId: string): void {
  if (!REQUEST_ID_PATTERN.test(requestId)) {
    throw new TypeError('Request id must contain 8-64 letters, digits, underscores or hyphens')
  }
}

function assertIdempotencyKey(idempotencyKey: string): void {
  if (
    idempotencyKey.length === 0
    || idempotencyKey.length > 255
    || idempotencyKey.trim() !== idempotencyKey
    || /[\u0000-\u001F\u007F]/.test(idempotencyKey)
  ) {
    throw new TypeError('Idempotency key must be non-empty, trimmed and contain no control characters')
  }
}

function defaultRandomUuid(): string {
  if (typeof globalThis.crypto?.randomUUID !== 'function') {
    throw new Error('A secure randomUUID implementation is required to create request ids')
  }
  return globalThis.crypto.randomUUID()
}

/** Creates a trace id accepted by the Go gateway's X-Request-Id middleware. */
export function createRequestId(randomUUID: () => string = defaultRandomUuid): string {
  const requestId = randomUUID()
  assertRequestId(requestId)
  return requestId
}

/**
 * Builds platform-neutral transport headers. Every mutating request must carry
 * the same caller-owned idempotency key across retries of that operation.
 */
export function buildRequestHeaders(
  method: HttpMethod,
  idempotencyKey?: string,
  requestId?: string,
): Record<string, string> {
  const isMutation = method !== 'GET'
  if (isMutation) {
    if (idempotencyKey === undefined) {
      throw new TypeError('Idempotency key is required for mutating requests')
    }
    assertIdempotencyKey(idempotencyKey)
  }

  const traceId = requestId ?? createRequestId()
  assertRequestId(traceId)
  const headers: Record<string, string> = { 'X-Request-Id': traceId }

  if (isMutation && idempotencyKey !== undefined) {
    headers['Idempotency-Key'] = idempotencyKey
  }

  return headers
}
