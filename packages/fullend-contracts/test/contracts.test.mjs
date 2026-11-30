import assert from 'node:assert/strict'
import test from 'node:test'

import * as contract from '../src/index.ts'
import {
  ApiError,
  buildRequestHeaders,
  calibrateServerTime,
  createRequestId,
  formatMoneyMinor,
  fromWireMoney,
  isMoneyMinor,
  parseApiError,
  parseServerTime,
  serverNow,
  toWireMoney,
} from '../src/index.ts'

test('current Go flat error envelope preserves stable code and request id', () => {
  const error = parseApiError(
    422,
    { code: 'INSUFFICIENT_BALANCE', message: 'insufficient balance', request_id: 'req-current' },
    'req-header',
  )

  assert.ok(error instanceof ApiError)
  assert.equal(error.name, 'ApiError')
  assert.equal(error.code, 'INSUFFICIENT_BALANCE')
  assert.equal(error.message, 'insufficient balance')
  assert.equal(error.status, 422)
  assert.equal(error.requestId, 'req-current')
  assert.equal(error.retryable, false)
  assert.equal(ApiError.is(error), true)
})

test('rate-limit errors preserve the server retry delay', () => {
  const error = parseApiError(
    429,
    { code: 'RATE_LIMITED', message: 'too many requests', request_id: 'req-rate' },
    'req-header',
    2_000,
  )

  assert.equal(error.code, 'RATE_LIMITED')
  assert.equal(error.retryAfterMs, 2_000)
  assert.equal(error.retryable, true)
})

test('H5 nested error envelope uses meta request id and explicit retryability', () => {
  const error = parseApiError(503, {
    error: { code: 'UNAVAILABLE', message: 'try later', retryable: false, details: { region: 'test' } },
    meta: { request_id: 'req-nested' },
  })

  assert.equal(error.code, 'UNAVAILABLE')
  assert.equal(error.requestId, 'req-nested')
  assert.equal(error.retryable, false)
  assert.deepEqual(error.details, { region: 'test' })
})

test('malformed error bodies fall back to HTTP status and header request id', () => {
  const error = parseApiError(502, '<html>bad gateway</html>', 'req-header')

  assert.equal(error.code, 'HTTP_502')
  assert.equal(error.status, 502)
  assert.equal(error.requestId, 'req-header')
  assert.equal(error.retryable, true)
})

test('money minor units accept only safe integers', () => {
  assert.equal(isMoneyMinor(0), true)
  assert.equal(isMoneyMinor(-1), true)
  assert.equal(isMoneyMinor(Number.MAX_SAFE_INTEGER), true)
  assert.equal(isMoneyMinor(1.5), false)
  assert.equal(isMoneyMinor(Number.NaN), false)
  assert.equal(isMoneyMinor(Number.POSITIVE_INFINITY), false)
  assert.equal(isMoneyMinor(Number.MAX_SAFE_INTEGER + 1), false)
  assert.equal(isMoneyMinor('100'), false)
})

test('wire money conversion preserves integer minor units and currency', () => {
  assert.deepEqual(toWireMoney(12_345, 'CNY'), { amount_minor: 12_345, currency: 'CNY' })
  assert.deepEqual(fromWireMoney({ amount_minor: 12_345, currency: 'CNY' }), {
    amountMinor: 12_345,
    currency: 'CNY',
  })
  assert.throws(() => toWireMoney(12.5, 'CNY'), /safe integer/i)
  assert.throws(() => fromWireMoney({ amount_minor: '12', currency: 'CNY' }), /safe integer/i)
})

test('fiat formatting uses exact minor units even at the safe integer boundary', () => {
  assert.equal(formatMoneyMinor(123_456, 'CNY'), '¥1,234.56')
  assert.equal(formatMoneyMinor(Number.MAX_SAFE_INTEGER, 'CNY'), '¥90,071,992,547,409.91')
  assert.equal(formatMoneyMinor(-5_000, 'CNY'), '-¥50.00')
})

test('money formatting uses authoritative currency scales', () => {
  assert.equal(formatMoneyMinor(1_000_000, 'USDT'), '1.000000 USDT')
  assert.equal(formatMoneyMinor(100_000_000, 'BTC'), '1.00000000 BTC')
  assert.equal(formatMoneyMinor(100_000_000, 'ETH'), '1.00000000 ETH')
  assert.equal(formatMoneyMinor(12_345, 'USD', 'en-US'), '$123.45')
  assert.equal(formatMoneyMinor(123_400, 'JPY', 'en-US'), '¥123,400')
  assert.equal(formatMoneyMinor(123_400, 'KRW', 'zh-CN'), '₩123,400')
  assert.equal(formatMoneyMinor(123_400, 'VND', 'zh-CN'), '₫123,400')
})

test('server time calibration corrects a device clock that is five seconds slow', () => {
  const local = 1_700_000_000_000
  const monotonic = 10_000
  const calibrated = calibrateServerTime(local + 5_000, local, monotonic)

  assert.deepEqual(calibrated, {
    serverTimeMs: local + 5_000,
    receivedAtLocalMs: local,
    receivedAtMonotonicMs: monotonic,
    offsetMs: 5_000,
  })
  assert.equal(serverNow(calibrated, monotonic + 2_000), local + 7_000)
})

test('server time accepts fractional monotonic samples and rounds elapsed milliseconds', () => {
  const local = 1_700_000_000_000
  const monotonic = 10_000.25
  const calibrated = calibrateServerTime(local + 5_000, local, monotonic)

  assert.equal(calibrated.receivedAtMonotonicMs, monotonic)
  assert.equal(serverNow(calibrated, 10_000.74), local + 5_000)
  assert.equal(serverNow(calibrated, 10_001.75), local + 5_002)
  assert.equal(serverNow(calibrated, 12_001.75), local + 7_002)
})

test('server time projection ignores forward and backward wall-clock jumps', () => {
  const local = 1_700_000_000_000
  const monotonic = 50_000.25
  let wallClock = local
  const calibrated = calibrateServerTime(wallClock + 5_000, wallClock, monotonic)

  wallClock += 86_400_000
  assert.equal(serverNow(calibrated, monotonic + 2_000.25), local + 7_000)
  wallClock -= 172_800_000
  assert.equal(serverNow(calibrated, monotonic + 4_000.25), local + 9_000)
})

test('server time rejects non-finite monotonic samples and unsafe projections', () => {
  for (const monotonic of [Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
    assert.throws(() => calibrateServerTime(0, 0, monotonic), /finite/i)
    assert.throws(() => serverNow(calibrateServerTime(0, 0, 0), monotonic), /finite/i)
  }

  const nearLimit = calibrateServerTime(Number.MAX_SAFE_INTEGER, 0, 0)
  assert.throws(() => serverNow(nearLimit, 1), /safe integer/i)
})

test('RFC3339 server time is parsed before applying monotonic drift', () => {
  const calibrated = parseServerTime('2023-11-14T22:13:20.000Z', 1_700_000_000_000, 100)

  assert.equal(calibrated.offsetMs, 0)
  assert.equal(serverNow(calibrated, 350), 1_700_000_000_250)
  assert.throws(() => parseServerTime('not-a-time', 1_700_000_000_000, 100), /RFC3339/i)
})

test('RFC3339 parser rejects impossible calendar dates and times', () => {
  for (const value of [
    '2026-02-30T00:00:00Z',
    '2026-02-29T00:00:00Z',
    '2026-04-31T00:00:00Z',
    '2026-13-01T00:00:00Z',
    '2026-01-01T24:00:00Z',
    '2026-01-01T00:60:00Z',
    '2026-01-01T00:00:60Z',
    '2026-01-01T00:00:00+24:00',
  ]) {
    assert.throws(() => parseServerTime(value, 0, 0), /RFC3339/i, value)
  }
  assert.equal(
    parseServerTime('2024-02-29T23:59:59.123456789+08:00', 0, 0).serverTimeMs,
    Date.parse('2024-02-29T15:59:59.123Z'),
  )
})

test('mutation headers require and preserve an idempotency key', () => {
  assert.deepEqual(buildRequestHeaders('POST', 'operation-123', 'request-123'), {
    'X-Request-Id': 'request-123',
    'Idempotency-Key': 'operation-123',
  })
  assert.throws(() => buildRequestHeaders('POST', undefined, 'request-123'), /idempotency/i)
  assert.throws(() => buildRequestHeaders('PATCH', '', 'request-123'), /idempotency/i)
  assert.throws(() => buildRequestHeaders('DELETE', 'bad\r\nkey', 'request-123'), /idempotency/i)
})

test('safe requests omit idempotency while retaining a trace header', () => {
  assert.deepEqual(buildRequestHeaders('GET', undefined, 'request-123'), {
    'X-Request-Id': 'request-123',
  })
})

test('authentication operations use the shared idempotency exception table', () => {
  assert.deepEqual(contract.IDEMPOTENCY_KEY_EXEMPT_OPERATIONS, ['login', 'refreshSession', 'logout'])
  for (const operationId of contract.IDEMPOTENCY_KEY_EXEMPT_OPERATIONS) {
    assert.deepEqual(buildRequestHeaders('POST', undefined, 'request-123', operationId), {
      'X-Request-Id': 'request-123',
    })
    assert.deepEqual(buildRequestHeaders('POST', 'ignored-key', 'request-123', operationId), {
      'X-Request-Id': 'request-123',
    })
  }
  assert.throws(
    () => buildRequestHeaders('POST', undefined, 'request-123', 'register'),
    /idempotency/i,
  )
  assert.throws(() => buildRequestHeaders('POST', undefined, 'request-123'), /idempotency/i)
})

test('request ids satisfy the Go gateway trace-header grammar', () => {
  const requestId = createRequestId(() => '123e4567-e89b-42d3-a456-426614174000')

  assert.equal(requestId, '123e4567-e89b-42d3-a456-426614174000')
  assert.deepEqual(buildRequestHeaders('GET', undefined, requestId), {
    'X-Request-Id': requestId,
  })
  assert.throws(() => buildRequestHeaders('GET', undefined, 'bad id'), /request id/i)
})
