import { describe, expect, it } from '@ohos/hypium'
import {
  ApiClient,
  ApiError,
  buildRequestHeaders,
  parseApiError,
  type HttpTransport,
  type NativeHttpResponse,
} from '../../../main/ets/core/ApiClient.ets'
import { formatMoneyMinor, fromWireMoney, isMoneyMinor, toWireMoney } from '../../../main/ets/core/Money.ets'
import {
  calibrateServerTime,
  parseServerTime,
  serverNow,
  type MonotonicClock,
} from '../../../main/ets/core/ServerTime.ets'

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
    method: string,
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
  constructor(private readonly wall: number, private readonly monotonic: number) {}

  wallNowMs(): number {
    return this.wall
  }

  monotonicNowMs(): number {
    return this.monotonic
  }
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

function captureError(action: () => void): unknown {
  try {
    action()
  } catch (error) {
    return error
  }
  throw new Error('Expected action to throw')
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

  it('rejects non-safe and fractional money values', 0, () => {
    for (const value of [1.5, Number.NaN, Number.POSITIVE_INFINITY, Number.MAX_SAFE_INTEGER + 1]) {
      expect(isMoneyMinor(value)).assertFalse()
      expect(captureError(() => formatMoneyMinor(value, 'CNY'))).assertInstanceOf('TypeError')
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
  it('preserves stable flat API errors and request ids', 0, () => {
    const error = parseApiError(422, {
      code: 'INSUFFICIENT_BALANCE',
      message: 'insufficient balance',
      request_id: 'body-request-123',
    })
    expect(error instanceof ApiError).assertTrue()
    expect(error.name).assertEqual('ApiError')
    expect(error.code).assertEqual('INSUFFICIENT_BALANCE')
    expect(error.status).assertEqual(422)
    expect(error.requestId).assertEqual('body-request-123')
    expect(error.retryable).assertFalse()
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
    const result = await client.request<{ id: string }>('/games/game-1')

    expect(transport.lastUrl).assertEqual('https://api.example.invalid/v1/games/game-1')
    expect(transport.lastMethod).assertEqual('GET')
    expect(transport.lastHeaders['Authorization']).assertEqual('Bearer test-access-token')
    expect(transport.lastHeaders['X-Request-Id']).assertEqual('client-request-123')
    expect(transport.lastHeaders['Content-Type']).assertEqual('application/json')
    expect(transport.lastHeaders['Idempotency-Key']).assertUndefined()
    expect(JSON.stringify(result.data)).assertEqual('{"id":"game-1"}')
    expect(result.requestId).assertEqual('server-request-123')
    expect(result.serverTime?.offsetMs).assertEqual(0)
  })

  it('reuses the caller idempotency key and sends the exact mutation body', 0, async () => {
    const { client, transport } = createClient()
    await client.request('/bets', 'POST', {
      idempotencyKey: 'stable-operation-123',
      body: { table_id: 'table-1', amount_minor: 1_000, currency: 'CNY' },
    })

    expect(transport.lastHeaders['Idempotency-Key']).assertEqual('stable-operation-123')
    expect(transport.lastBody).assertEqual(
      '{"table_id":"table-1","amount_minor":1000,"currency":"CNY"}',
    )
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

    let caught: unknown
    try {
      await client.request('/bets', 'POST', {
        idempotencyKey: 'stable-operation-123',
        body: { table_id: 'table-2', amount_minor: 1_000, currency: 'CNY' },
      })
    } catch (error) {
      caught = error
    }

    expect(caught instanceof ApiError).assertTrue()
    const apiError = caught as ApiError
    expect(apiError.code).assertEqual('IDEMPOTENCY_CONFLICT')
    expect(apiError.requestId).assertEqual('body-request-123')
    expect(apiError.retryable).assertFalse()
    expect(transport.calls).assertEqual(1)
  })

  it('maps transport failures without leaking endpoint or credential details', 0, async () => {
    const { client, transport } = createClient()
    transport.failure = new Error('secret transport diagnostic')

    let caught: unknown
    try {
      await client.request('/me')
    } catch (error) {
      caught = error
    }

    expect(caught instanceof ApiError).assertTrue()
    const apiError = caught as ApiError
    expect(apiError.code).assertEqual('NETWORK_ERROR')
    expect(apiError.retryable).assertTrue()
    expect(apiError.message.includes('secret')).assertFalse()
  })
})
}
