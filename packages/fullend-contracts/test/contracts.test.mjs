import assert from 'node:assert/strict'
import test from 'node:test'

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

test('crypto and zero-decimal fiat currency formatting retain their scale', () => {
  assert.equal(formatMoneyMinor(123_456, 'USDT'), '1,234.56 USDT')
  assert.equal(formatMoneyMinor(123_400, 'JPY', 'en-US'), '¥123,400')
})

test('server time calibration corrects a device clock that is five seconds slow', () => {
  const local = 1_700_000_000_000
  const calibrated = calibrateServerTime(local + 5_000, local)

  assert.deepEqual(calibrated, {
    serverTimeMs: local + 5_000,
    receivedAtLocalMs: local,
    offsetMs: 5_000,
  })
  assert.equal(serverNow(calibrated, local + 2_000), local + 7_000)
})

test('RFC3339 server time is parsed before applying clock drift', () => {
  const calibrated = parseServerTime('2023-11-14T22:13:20.000Z', 1_700_000_000_000)

  assert.equal(calibrated.offsetMs, 0)
  assert.equal(serverNow(calibrated, 1_700_000_000_250), 1_700_000_000_250)
  assert.throws(() => parseServerTime('not-a-time', 1_700_000_000_000), /RFC3339/i)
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

test('request ids satisfy the Go gateway trace-header grammar', () => {
  const requestId = createRequestId(() => '123e4567-e89b-42d3-a456-426614174000')

  assert.equal(requestId, '123e4567-e89b-42d3-a456-426614174000')
  assert.deepEqual(buildRequestHeaders('GET', undefined, requestId), {
    'X-Request-Id': requestId,
  })
  assert.throws(() => buildRequestHeaders('GET', undefined, 'bad id'), /request id/i)
})
