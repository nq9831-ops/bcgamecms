import type http from '@kit.NetworkKit'
import { describe, expect, it } from '@ohos/hypium'
import {
  ApiClient,
  ApiError,
  NativeHttpTransport,
  adaptNetworkKitResponse,
  buildRequestHeaders,
  parseApiError,
  type HttpMethod,
  type HttpTransport,
  type NativeHttpCallback,
  type NativeHttpPayload,
  type NativeHttpRequest,
  type NativeHttpResponse,
} from '../../../main/ets/core/ApiClient.ets'
import { formatMoneyMinor, fromWireMoney, isMoneyMinor, toWireMoney } from '../../../main/ets/core/Money.ets'
import {
  calibrateServerTime,
  parseServerTime,
  serverNow,
  type MonotonicClock,
} from '../../../main/ets/core/ServerTime.ets'

interface GameDto {
  id: string
}

class FakeTransport implements HttpTransport {
  public lastUrl = ''
  public lastMethod = ''
  public lastHeaders: Record<string, string> = {}
  public lastBody = ''
  public calls = 0
  public response: NativeHttpResponse = {
    responseCode: 200,
    headers: { 'X-Request-Id': 'server-request-123' },
    result: JSON.stringify({
      data: { id: 'game-1' },
      meta: { request_id: 'server-request-123', server_time: '2023-11-14T22:13:20.000Z' },
    }),
  }
  public failure: Error | undefined = undefined

  async send(
    url: string,
    method: HttpMethod,
    headers: Record<string, string>,
    body: string,
  ): Promise<NativeHttpResponse> {
    this.calls++
    this.lastUrl = url
    this.lastMethod = method
    this.lastHeaders = headers
    this.lastBody = body
    if (this.failure !== undefined) {
      throw this.failure
    }
    return this.response
  }
}

class FakeClock implements MonotonicClock {
  private readonly wall: number
  private readonly monotonic: number

  constructor(wall: number, monotonic: number) {
    this.wall = wall
    this.monotonic = monotonic
  }

  wallNowMs(): number {
    return this.wall
  }

  monotonicNowMs(): number {
    return this.monotonic
  }
}

class FakeNativeRequest implements NativeHttpRequest {
  public calls = 0
  public destroyCalls = 0
  public throwOnRequest = false
  public url = ''
  public options: http.HttpRequestOptions | undefined = undefined
  public callback: NativeHttpCallback | undefined = undefined

  request(
    url: string,
    options: http.HttpRequestOptions,
    callback: NativeHttpCallback,
  ): void {
    this.calls++
    this.url = url
    this.options = options
    this.callback = callback
    if (this.throwOnRequest) {
      throw new Error('synchronous transport diagnostic')
    }
  }

  destroy(): void {
    this.destroyCalls++
  }
}

function requireRecord(value: Object): Record<string, Object> {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    throw new TypeError('Expected an object DTO')
  }
  return value as Record<string, Object>
}

function parseGameDto(value: Object): GameDto {
  const record = requireRecord(value)
  const id = record['id']
  if (typeof id !== 'string' || id.length === 0) {
    throw new TypeError('Game id must be a non-empty string')
  }
  return { id }
}

function validateRecord(value: Object): Record<string, Object> {
  return requireRecord(value)
}

function validateArray(value: Object): Object[] {
  if (!Array.isArray(value)) {
    throw new TypeError('Expected an array DTO')
  }
  return value as Object[]
}

function createClient(): { client: ApiClient; transport: FakeTransport } {
  const transport = new FakeTransport()
  const client = new ApiClient({
    baseUrl: 'https://api.example.invalid/v1',
    accessToken: 'test-access-token',
    requestId: () => 'client-request-123',
    clock: new FakeClock(1_700_000_000_000, 10_000.25),
    transport,
  })
  return { client, transport }
}

function nativeResponse(responseCode = 200, result = '{"ok":true}'): NativeHttpPayload {
  return {
    responseCode,
    headers: { 'X-Request-Id': 'server-request-123' },
    result,
  }
}

function captureError(action: () => void): Object | undefined {
  try {
    action()
  } catch (error) {
    return error
  }
  throw new Error('Expected action to throw')
}

async function captureApiError(action: () => Promise<Object>): Promise<ApiError | undefined> {
  try {
    await action()
  } catch (error) {
    if (error instanceof ApiError) {
      return error
    }
  }
  return undefined
}

async function captureTransportError(action: () => Promise<Object>): Promise<Error | undefined> {
  try {
    await action()
  } catch (error) {
    if (error instanceof Error) {
      return error
    }
  }
  return undefined
}

export default function ContractsTest(): void {
  describe('Harmony money contract', () => {
    it('formats exact minor units at the safe integer boundary', 0, () => {
      expect(formatMoneyMinor(123_456, 'CNY')).assertEqual('¥1,234.56')
      expect(formatMoneyMinor(Number.MAX_SAFE_INTEGER, 'CNY')).assertEqual('¥90,071,992,547,409.91')
      expect(formatMoneyMinor(-5_000, 'CNY')).assertEqual('-¥50.00')
    })

    it('uses authoritative currency scales', 0, () => {
      expect(formatMoneyMinor(1_000_000, 'USDT')).assertEqual('1.000000 USDT')
      expect(formatMoneyMinor(100_000_000, 'BTC')).assertEqual('1.00000000 BTC')
      expect(formatMoneyMinor(123_400, 'JPY')).assertEqual('¥123,400')
    })

    it('formats KRW and VND with the shared narrow symbols', 0, () => {
      expect(formatMoneyMinor(123_400, 'KRW')).assertEqual('₩123,400')
      expect(formatMoneyMinor(-123_400, 'VND', 'en-US')).assertEqual('-₫123,400')
    })

    it('supports ETH at eight decimal places in display and wire money', 0, () => {
      expect(formatMoneyMinor(100_000_000, 'ETH')).assertEqual('1.00000000 ETH')
      expect(JSON.stringify(toWireMoney(100_000_000, 'ETH'))).assertEqual(
        '{"amount_minor":100000000,"currency":"ETH"}',
      )
      expect(JSON.stringify(fromWireMoney({ amount_minor: 100_000_000, currency: 'ETH' }))).assertEqual(
        '{"amountMinor":100000000,"currency":"ETH"}',
      )
    })

    it('rejects non-safe and fractional money values', 0, () => {
      for (const value of [1.5, Number.NaN, Number.POSITIVE_INFINITY, Number.MAX_SAFE_INTEGER + 1, '12']) {
        expect(isMoneyMinor(value)).assertFalse()
        expect(captureError(() => formatMoneyMinor(value as number, 'CNY'))).assertInstanceOf('TypeError')
      }
    })

    it('preserves integer minor units in the wire representation', 0, () => {
      expect(JSON.stringify(toWireMoney(12_345, 'CNY'))).assertEqual(
        '{"amount_minor":12345,"currency":"CNY"}',
      )
      expect(JSON.stringify(fromWireMoney({ amount_minor: 12_345, currency: 'CNY' }))).assertEqual(
        '{"amountMinor":12345,"currency":"CNY"}',
      )
      expect(captureError(() => toWireMoney(12.5, 'CNY'))).assertInstanceOf('TypeError')
    })

    it('validates wire money fields before constructing a DTO', 0, () => {
      expect(captureError(() => fromWireMoney({ amount_minor: '12', currency: 'CNY' })))
        .assertInstanceOf('TypeError')
      expect(captureError(() => fromWireMoney({ amount_minor: 12, currency: 2 })))
        .assertInstanceOf('TypeError')
      expect(captureError(() => fromWireMoney(null))).assertInstanceOf('TypeError')
    })
  })

  describe('Harmony server time contract', () => {
    it('calibrates device drift and projects only monotonic elapsed time', 0, () => {
      const local = 1_700_000_000_000
      const calibrated = calibrateServerTime(local + 5_000, local, 10_000.25)
      expect(calibrated.offsetMs).assertEqual(5_000)
      expect(serverNow(calibrated, 12_000.5)).assertEqual(local + 7_000)
    })

    it('parses RFC3339 and accepts fractional monotonic samples', 0, () => {
      const calibrated = parseServerTime(
        '2024-02-29T23:59:59.123456789+08:00',
        0,
        100.5,
      )
      expect(calibrated.serverTimeMs).assertEqual(Date.parse('2024-02-29T15:59:59.123Z'))
      expect(serverNow(calibrated, 101.24)).assertEqual(calibrated.serverTimeMs + 1)
    })

    it('rejects impossible RFC3339 calendar values', 0, () => {
      for (const value of [
        '2026-02-30T00:00:00Z',
        '2026-02-29T00:00:00Z',
        '2026-01-01T24:00:00Z',
        '2026-01-01T00:00:00+24:00',
      ]) {
        expect(captureError(() => parseServerTime(value, 0, 0))).assertInstanceOf('TypeError')
      }
    })

    it('rejects non-finite monotonic samples and unsafe projections', 0, () => {
      expect(captureError(() => calibrateServerTime(0, 0, Number.NaN))).assertInstanceOf('TypeError')
      const nearLimit = calibrateServerTime(Number.MAX_SAFE_INTEGER, 0, 0)
      expect(captureError(() => serverNow(nearLimit, 1))).assertInstanceOf('TypeError')
    })
  })

  describe('Harmony API client contract', () => {
    it('rejects HTTPS base URLs without a valid host', 0, () => {
      for (const baseUrl of [
        'https://',
        'https:///v1',
        'https://:443/v1',
        'https://api.example.invalid:not-a-port/v1',
        'https://[1::2::3]/v1',
      ]) {
        expect(captureError(() => new ApiClient({ baseUrl, transport: new FakeTransport() })))
          .assertInstanceOf('TypeError')
      }
    })

    it('rejects base URL credentials queries and fragments', 0, () => {
      for (const baseUrl of [
        'https://user:password@api.example.invalid/v1',
        'https://api.example.invalid/v1?token=secret',
        'https://api.example.invalid/v1#section',
      ]) {
        expect(captureError(() => new ApiClient({ baseUrl, transport: new FakeTransport() })))
          .assertInstanceOf('TypeError')
      }
    })

    it('rejects numeric dotted hosts with IPv4 octets outside zero to 255', 0, () => {
      for (const baseUrl of [
        'https://256.1.1.1/v1',
        'https://999.999.999.999/v1',
        'https://1.2.3.256/v1',
        'https://08.0.0.1/v1',
        'https://001.002.003.004/v1',
      ]) {
        expect(captureError(() => new ApiClient({ baseUrl, transport: new FakeTransport() })))
          .assertInstanceOf('TypeError')
      }
    })

    it('accepts IPv4 hosts at the zero and 255 octet boundaries', 0, () => {
      for (const baseUrl of [
        'https://0.0.0.0/v1',
        'https://255.255.255.255/v1',
        'https://192.168.1.10:8443/v1',
      ]) {
        new ApiClient({ baseUrl, transport: new FakeTransport() })
      }
    })

    it('accepts case-insensitive HTTPS hosts and valid ports', 0, () => {
      for (const baseUrl of [
        'HTTPS://api.example.invalid/v1',
        'https://api.example.invalid:8443/v1',
        'https://[::1]:8443/v1',
      ]) {
        new ApiClient({ baseUrl, transport: new FakeTransport() })
      }
    })

    it('preserves stable flat API errors and request ids', 0, () => {
      const error = parseApiError(422, {
        code: 'INSUFFICIENT_BALANCE',
        message: 'insufficient balance',
        request_id: 'body-request-123',
        details: { field: 'amount_minor' },
      })
      expect(error instanceof ApiError).assertTrue()
      expect(error.name).assertEqual('ApiError')
      expect(error.code).assertEqual('INSUFFICIENT_BALANCE')
      expect(error.status).assertEqual(422)
      expect(error.requestId).assertEqual('body-request-123')
      expect(error.retryable).assertFalse()
      expect(JSON.stringify(error.details)).assertEqual('{"field":"amount_minor"}')
    })

    it('normalizes malformed errors to retryable HTTP failures', 0, () => {
      const error = parseApiError(502, '<html>bad gateway</html>', 'header-request-123')
      expect(error.code).assertEqual('HTTP_502')
      expect(error.requestId).assertEqual('header-request-123')
      expect(error.retryable).assertTrue()
    })

    it('requires stable idempotency keys for mutations and exempts auth operations', 0, () => {
      expect(JSON.stringify(buildRequestHeaders('POST', 'operation-123', 'client-request-123')))
        .assertEqual('{"X-Request-Id":"client-request-123","Idempotency-Key":"operation-123"}')
      expect(captureError(() => buildRequestHeaders('POST', undefined, 'client-request-123')))
        .assertInstanceOf('TypeError')
      expect(JSON.stringify(buildRequestHeaders('POST', 'ignored-key', 'client-request-123', 'login')))
        .assertEqual('{"X-Request-Id":"client-request-123"}')
    })

    it('sends native authenticated JSON and calibrates the response clock', 0, async () => {
      const { client, transport } = createClient()
      const result = await client.request<GameDto>('/games/game-1', 'GET', {
        validateData: parseGameDto,
      })

      expect(transport.lastUrl).assertEqual('https://api.example.invalid/v1/games/game-1')
      expect(transport.lastMethod).assertEqual('GET')
      expect(transport.lastHeaders['Authorization']).assertEqual('Bearer test-access-token')
      expect(transport.lastHeaders['X-Request-Id']).assertEqual('client-request-123')
      expect(transport.lastHeaders['Content-Type']).assertEqual('application/json')
      expect(transport.lastHeaders['Idempotency-Key']).assertUndefined()
      expect(JSON.stringify(result.data)).assertEqual('{"id":"game-1"}')
      expect(result.requestId).assertEqual('server-request-123')
      expect(result.serverTime?.offsetMs).assertEqual(0)
      expect(result.meta?.request_id).assertEqual('server-request-123')
      expect(result.meta?.server_time).assertEqual('2023-11-14T22:13:20.000Z')
      expect(result.meta?.next_cursor).assertUndefined()
      expect(result.meta?.has_more).assertUndefined()
    })

    it('reuses the caller idempotency key and sends the exact mutation body', 0, async () => {
      const { client, transport } = createClient()
      await client.request<Record<string, Object>>('/bets', 'POST', {
        idempotencyKey: 'stable-operation-123',
        body: { table_id: 'table-1', amount_minor: 1_000, currency: 'CNY' },
        validateData: validateRecord,
      })

      expect(transport.lastHeaders['Idempotency-Key']).assertEqual('stable-operation-123')
      expect(transport.lastBody).assertEqual(
        '{"table_id":"table-1","amount_minor":1000,"currency":"CNY"}',
      )
    })

    it('returns validated cursor pagination metadata', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        data: [{ id: 'transaction-1' }],
        meta: {
          request_id: 'server-request-123',
          server_time: '2023-11-14T22:13:20.000Z',
          next_cursor: 'cursor-next-123',
          has_more: true,
        },
      })

      const result = await client.request<Object[]>('/wallets/wallet-1/transactions', 'GET', {
        validateData: validateArray,
      })
      expect(result.meta?.next_cursor).assertEqual('cursor-next-123')
      expect(result.meta?.has_more).assertTrue()
    })

    it('represents a nullable cursor on the final page', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        data: [],
        meta: {
          request_id: 'server-request-123',
          server_time: '2023-11-14T22:13:20.000Z',
          next_cursor: null,
          has_more: false,
        },
      })

      const result = await client.request<Object[]>('/games', 'GET', { validateData: validateArray })
      expect(result.meta?.next_cursor).assertEqual(null)
      expect(result.meta?.has_more).assertFalse()
    })

    it('rejects malformed pagination metadata', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        data: [],
        meta: {
          request_id: 'server-request-123',
          server_time: '2023-11-14T22:13:20.000Z',
          next_cursor: 42,
          has_more: true,
        },
      })

      const error = await captureApiError(() => client.request<Object[]>('/games', 'GET', {
        validateData: validateArray,
      }))
      expect(error?.code).assertEqual('INVALID_RESPONSE')
    })

    it('rejects pagination that claims more pages without a cursor', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        data: [],
        meta: {
          request_id: 'server-request-123',
          server_time: '2023-11-14T22:13:20.000Z',
          next_cursor: null,
          has_more: true,
        },
      })

      const error = await captureApiError(() => client.request<Object[]>('/games', 'GET', {
        validateData: validateArray,
      }))
      expect(error?.code).assertEqual('INVALID_RESPONSE')
    })

    it('requires response data to pass the caller DTO validator', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        data: { id: 42 },
        meta: { request_id: 'server-request-123', server_time: '2023-11-14T22:13:20.000Z' },
      })

      const error = await captureApiError(() => client.request<GameDto>('/games/game-1', 'GET', {
        validateData: parseGameDto,
      }))
      expect(error?.code).assertEqual('INVALID_RESPONSE')
    })

    it('rejects success envelopes without data', 0, async () => {
      const { client, transport } = createClient()
      transport.response.result = JSON.stringify({
        meta: { request_id: 'server-request-123', server_time: '2023-11-14T22:13:20.000Z' },
      })

      const error = await captureApiError(() => client.request<GameDto>('/games/game-1', 'GET', {
        validateData: parseGameDto,
      }))
      expect(error?.code).assertEqual('INVALID_RESPONSE')
    })

    it('parses rate-limit headers case-insensitively', 0, () => {
      const error = parseApiError(429, {
        code: 'RATE_LIMITED',
        message: 'retry later',
        request_id: 'body-request-123',
      }, 'header-request-123', {
        'rEtRy-AfTeR': '7',
        'x-ratelimit-limit': '20',
        'X-RATELIMIT-REMAINING': '0',
        'x-RateLimit-Reset': '1800000000',
      })

      expect(error.retryAfterSeconds).assertEqual(7)
      expect(error.rateLimitLimit).assertEqual(20)
      expect(error.rateLimitRemaining).assertEqual(0)
      expect(error.rateLimitReset).assertEqual(1_800_000_000)
    })

    it('accepts zero Retry-After without changing retryability', 0, () => {
      const error = parseApiError(429, {
        code: 'RATE_LIMITED',
        message: 'retry immediately',
      }, 'header-request-123', { 'Retry-After': '0' })

      expect(error.retryAfterSeconds).assertEqual(0)
      expect(error.retryable).assertTrue()
    })

    it('ignores invalid rate-limit header values', 0, () => {
      const error = parseApiError(429, { code: 'RATE_LIMITED', message: 'retry later' }, null, {
        'Retry-After': 'later',
        'X-RateLimit-Limit': '-1',
        'X-RateLimit-Remaining': '0.5',
        'X-RateLimit-Reset': 'not-a-timestamp',
      })
      expect(error.retryAfterSeconds).assertUndefined()
      expect(error.rateLimitLimit).assertUndefined()
      expect(error.rateLimitRemaining).assertUndefined()
      expect(error.rateLimitReset).assertUndefined()
      expect(error.retryable).assertTrue()
    })

    it('maps HTTP error envelopes without retrying behind the caller', 0, async () => {
      const { client, transport } = createClient()
      transport.response = {
        responseCode: 409,
        headers: { 'x-request-id': 'header-request-123' },
        result: JSON.stringify({
          code: 'IDEMPOTENCY_CONFLICT',
          message: 'operation key was reused with another body',
          request_id: 'body-request-123',
        }),
      }

      const apiError = await captureApiError(() => client.request<Record<string, Object>>('/bets', 'POST', {
        idempotencyKey: 'stable-operation-123',
        body: { table_id: 'table-2', amount_minor: 1_000, currency: 'CNY' },
        validateData: validateRecord,
      }))
      expect(apiError?.code).assertEqual('IDEMPOTENCY_CONFLICT')
      expect(apiError?.requestId).assertEqual('body-request-123')
      expect(apiError?.retryable).assertFalse()
      expect(transport.calls).assertEqual(1)
    })

    it('passes native 429 headers into the mapped API error', 0, async () => {
      const { client, transport } = createClient()
      transport.response = {
        responseCode: 429,
        headers: {
          'retry-after': '9',
          'x-ratelimit-limit': '10',
          'x-ratelimit-remaining': '0',
          'x-ratelimit-reset': '1800000000',
        },
        result: JSON.stringify({ code: 'RATE_LIMITED', message: 'retry later' }),
      }

      const error = await captureApiError(() => client.request<GameDto>('/games', 'GET', {
        validateData: parseGameDto,
      }))
      expect(error?.retryAfterSeconds).assertEqual(9)
      expect(error?.rateLimitLimit).assertEqual(10)
      expect(error?.rateLimitRemaining).assertEqual(0)
      expect(error?.rateLimitReset).assertEqual(1_800_000_000)
    })

    it('maps transport failures without leaking endpoint or credential details', 0, async () => {
      const { client, transport } = createClient()
      transport.failure = new Error('secret transport diagnostic')

      const apiError = await captureApiError(() => client.request<GameDto>('/me', 'GET', {
        validateData: parseGameDto,
      }))
      expect(apiError?.code).assertEqual('NETWORK_ERROR')
      expect(apiError?.retryable).assertTrue()
      expect(apiError?.message.includes('secret')).assertFalse()
    })
  })

  describe('Harmony NetworkKit response adapter', () => {
    it('adapts the real header field into normalized string headers', 0, () => {
      const response: http.HttpResponse = {
        responseCode: 200,
        header: {
          'X-Request-Id': 'server-request-123',
          'Content-Type': 'application/json',
        },
        result: '{"ok":true}',
      }

      const payload = adaptNetworkKitResponse(response)
      expect(payload.responseCode).assertEqual(200)
      expect(payload.headers['X-Request-Id']).assertEqual('server-request-123')
      expect(payload.headers['Content-Type']).assertEqual('application/json')
      expect(payload.result).assertEqual('{"ok":true}')
    })

    it('normalizes a missing native header field to an empty record', 0, () => {
      const response: http.HttpResponse = { responseCode: 204, result: '' }

      const payload = adaptNetworkKitResponse(response)
      expect(payload.responseCode).assertEqual(204)
      expect(Object.keys(payload.headers).length).assertEqual(0)
    })

    it('rejects malformed native header shapes and non-string values', 0, () => {
      const malformedHeaders: Object[] = [
        ['X-Request-Id', 'server-request-123'],
        { 'X-Request-Id': 42 },
      ]
      for (const header of malformedHeaders) {
        const response = {
          responseCode: 200,
          header,
          result: '{"ok":true}',
        } as http.HttpResponse
        expect(captureError(() => adaptNetworkKitResponse(response))).assertInstanceOf('TypeError')
      }
    })
  })

  describe('Harmony native HTTP lifecycle', () => {
    it('destroys a request after a successful callback', 0, async () => {
      const request = new FakeNativeRequest()
      const transport = new NativeHttpTransport(() => request)
      const pending = transport.send('https://api.example.invalid/v1/me', 'GET', {}, '')
      pending.catch(() => {})
      expect(request.callback).assertDefined()
      request.callback(undefined, nativeResponse())

      expect(request.destroyCalls).assertEqual(1)
      const response = await pending
      expect(response.responseCode).assertEqual(200)
      expect(response.result).assertEqual('{"ok":true}')
    })

    it('destroys a request after an HTTP error response', 0, async () => {
      const request = new FakeNativeRequest()
      const transport = new NativeHttpTransport(() => request)
      const pending = transport.send('https://api.example.invalid/v1/me', 'GET', {}, '')
      pending.catch(() => {})
      expect(request.callback).assertDefined()
      request.callback(undefined, nativeResponse(429, '{"code":"RATE_LIMITED"}'))

      expect(request.destroyCalls).assertEqual(1)
      const response = await pending
      expect(response.responseCode).assertEqual(429)
    })

    it('destroys a request after a network failure callback', 0, async () => {
      const request = new FakeNativeRequest()
      const transport = new NativeHttpTransport(() => request)
      const pending = transport.send('https://api.example.invalid/v1/me', 'GET', {}, '')
      pending.catch(() => {})
      expect(request.callback).assertDefined()
      request.callback(new Error('secret network diagnostic'), undefined)

      expect(request.destroyCalls).assertEqual(1)
      const error = await captureTransportError(() => pending)
      expect(error?.message).assertEqual('Native HTTP request failed')
    })

    it('destroys a request after a synchronous request exception', 0, async () => {
      const request = new FakeNativeRequest()
      request.throwOnRequest = true
      const transport = new NativeHttpTransport(() => request)

      const error = await captureTransportError(() =>
        transport.send('https://api.example.invalid/v1/me', 'GET', {}, ''))
      expect(request.destroyCalls).assertEqual(1)
      expect(error?.message).assertEqual('Native HTTP request failed')
    })

    it('destroys a request when the native payload is not a string', 0, async () => {
      const request = new FakeNativeRequest()
      const transport = new NativeHttpTransport(() => request)
      const pending = transport.send('https://api.example.invalid/v1/me', 'GET', {}, '')
      pending.catch(() => {})
      expect(request.callback).assertDefined()
      request.callback(undefined, { responseCode: 200, headers: {}, result: { unexpected: true } })

      expect(request.destroyCalls).assertEqual(1)
      const error = await captureTransportError(() => pending)
      expect(error?.message).assertEqual('Native HTTP request failed')
    })
  })
}
