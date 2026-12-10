import { afterEach, describe, expect, it, vi } from 'vitest'
import { TelemetryClient } from './client'

type Calls = Array<{ url: string; events: Array<Record<string, unknown>> }>

function fakeFetch(statuses: number[] = []) {
  const calls: Calls = []
  const queue = [...statuses]
  const mock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const status = queue.shift() ?? 200
    calls.push({
      url: String(input),
      events: JSON.parse(String(init?.body ?? '{}')).events as Array<Record<string, unknown>>,
    })
    return { ok: status >= 200 && status < 300, status } as Response
  })
  return { fetch: mock as unknown as typeof fetch, calls, mock }
}

const identity = {
  userId: 'u-1',
  deviceId: 'dev-1',
  sessionId: 'sess-1',
  locale: 'zh-CN',
  currency: 'CNY',
  appVersion: '1.2.3',
}

function idGenerator() {
  let n = 0
  return () => `evt-${++n}`
}

function makeClient(
  fetchImpl: typeof fetch,
  overrides: Partial<ConstructorParameters<typeof TelemetryClient>[0]> = {},
) {
  return new TelemetryClient({
    endpoint: '/v1/telemetry/events',
    identity,
    context: { page: '/bets', module: 'betslip' },
    fetch: fetchImpl,
    flushIntervalMs: 0,
    randomId: idGenerator(),
    ...overrides,
  })
}

afterEach(() => {
  vi.useRealTimers()
})

describe('H5 telemetry client', () => {
  it('flushes batches of at most 20 events with canonical fields only', async () => {
    const { fetch, calls } = fakeFetch()
    const client = makeClient(fetch)
    for (let i = 0; i < 25; i += 1) client.track('bet_submit', { outcome: 'submit' })
    await client.flush()

    expect(calls).toHaveLength(2)
    expect(calls[0]?.events).toHaveLength(20)
    expect(calls[1]?.events).toHaveLength(5)
    expect(calls[0]?.url).toBe('/v1/telemetry/events')
    const first = calls[0]?.events[0]
    expect(first).toMatchObject({
      event_name: 'bet_submit',
      device_id: 'dev-1',
      session_id: 'sess-1',
      user_id: 'u-1',
      page: '/bets',
      module: 'betslip',
      platform: 'h5',
      app_version: '1.2.3',
      locale: 'zh-CN',
      currency: 'CNY',
      schema_version: 1,
      attributes: { outcome: 'submit' },
    })
    expect(first?.event_id).toBe('evt-1')
    expect(first).not.toHaveProperty('ts_server')
    expect(first).not.toHaveProperty('trace_id')
    expect(first).not.toHaveProperty('source')
    expect(first).not.toHaveProperty('sampled')
    expect(Date.parse(String(first?.ts_client))).toBeGreaterThan(0)
  })

  it('drops the oldest events when the local queue overflows', async () => {
    const { fetch, calls } = fakeFetch()
    const client = makeClient(fetch, { maxQueue: 3 })
    for (let i = 0; i < 5; i += 1) client.track('promo_claim', { campaign_id: `c${i}` })

    await client.flush()
    const ids = calls[0]?.events.map((event) => event.event_id) ?? []
    expect(ids).toEqual(['evt-3', 'evt-4', 'evt-5'])
  })

  it('retries a failed batch with the original event_id', async () => {
    vi.useFakeTimers()
    const { fetch, calls } = fakeFetch([500, 200])
    const client = makeClient(fetch, { maxRetries: 2, retryBaseMs: 10 })
    client.track('bet_submit', { outcome: 'submit' })

    const pending = client.flush()
    await vi.advanceTimersByTimeAsync(10)
    await pending

    expect(calls).toHaveLength(2)
    expect(calls[0]?.events[0]?.event_id).toBe(calls[1]?.events[0]?.event_id)
  })

  it('drops a batch after the retry limit and accepts later events', async () => {
    vi.useFakeTimers()
    const { fetch, calls } = fakeFetch([500, 500, 500])
    const client = makeClient(fetch, { maxRetries: 2, retryBaseMs: 10 })
    client.track('promo_claim', { campaign_id: 'c1' })

    const pending = client.flush()
    await vi.advanceTimersByTimeAsync(10 + 20)
    await pending
    expect(calls).toHaveLength(3)

    client.track('promo_claim', { campaign_id: 'c2' })
    await client.flush()
    expect(calls).toHaveLength(4)
    expect(calls[3]?.events[0]?.attributes).toEqual({ campaign_id: 'c2' })
  })

  it('auto-flushes on the timer and disposes cleanly', async () => {
    vi.useFakeTimers()
    const { fetch, calls } = fakeFetch()
    const client = makeClient(fetch, { flushIntervalMs: 1000 })
    client.track('kyc_submit', { kyc_step: 'basic' })

    await vi.advanceTimersByTimeAsync(1000)
    expect(calls).toHaveLength(1)
    client.dispose()
    client.track('kyc_submit', { kyc_step: 'basic' })
    await vi.advanceTimersByTimeAsync(2000)
    expect(calls).toHaveLength(1)
  })

  it('rejects unknown events, PII keys and missing required identity', () => {
    const { fetch } = fakeFetch()
    const client = makeClient(fetch)
    expect(() => client.track('unknown_action' as never, {})).toThrow(/unknown event/)
    expect(() => client.track('bet_submit', { email: 'a@b.com' } as never)).toThrow(/PII/)
    expect(() => client.track('bet_submit', { unexpected: 'x' } as never)).toThrow(/unknown attribute/)
    expect(() => makeClient(fetch, { identity: { ...identity, deviceId: '' } }).track('bet_submit', {})).toThrow(
      /device_id/,
    )
  })

  it('accepts CMS-016 event names from the shared schema', async () => {
    const { fetch, calls } = fakeFetch()
    const client = makeClient(fetch)
    client.track('cms_content_impression', { content_id: 'content-1', action: 'impression' })
    await client.flush()
    expect(calls[0]?.events[0]?.event_name).toBe('cms_content_impression')
  })
})
