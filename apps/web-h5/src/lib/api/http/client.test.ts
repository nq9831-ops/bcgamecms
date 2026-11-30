import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiRequest, apiBaseUrl, DEFAULT_RETRIES, refreshAccessToken } from './client'
import { ApiError } from './errors'
import { getAccessToken, getRefreshToken, setAccessToken, setSessionTokens, clearSession } from './token'

// fetch 封装契约（09 §1）：Bearer 注入、错误包络、超时、有限重试。

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
    ...init,
  })
}

function okEnvelope(data: unknown, meta: Record<string, unknown> = {}): Response {
  return jsonResponse({ data, meta: { request_id: 'req-1', ...meta } })
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  setAccessToken(null)
  clearSession()
})

describe('apiRequest（fetch 封装）', () => {
  it('拼装 baseURL + query，解包 data/meta 并注入 Bearer', async () => {
    setAccessToken('tok-abc')
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope({ items: [] }, { has_more: false }))
    vi.stubGlobal('fetch', fetchMock)

    const result = await apiRequest<{ items: unknown[] }>({
      path: '/bets',
      query: { limit: 5, cursor: null, status: undefined },
    })

    expect(result.data).toEqual({ items: [] })
    expect(result.meta.requestId).toBe('req-1')
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe(`${apiBaseUrl()}/bets?limit=5`)
    const headers = init.headers as Record<string, string>
    expect(headers.Authorization).toBe('Bearer tok-abc')
    expect(headers['X-Request-Id']).toBeTruthy()
  })

  it('解析嵌套错误包络 {error:{code,message,request_id}} 为 ApiError', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        jsonResponse(
          {
            error: { code: 'BET_LIMIT_EXCEEDED', message: '单注最高 ¥50,000', retryable: false },
            meta: { request_id: 'req-err' },
          },
          { status: 422 },
        ),
      ),
    )

    const error = await apiRequest({ path: '/bets', method: 'POST', body: {} }).catch((e) => e)
    expect(error).toBeInstanceOf(ApiError)
    expect(error).toMatchObject({
      code: 'BET_LIMIT_EXCEEDED',
      status: 422,
      requestId: 'req-err',
      retryable: false,
    })
  })

  it('解析扁平错误包络 {code,message,request_id}', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        jsonResponse({ code: 'UNAUTHORIZED', message: 'token expired', request_id: 'req-2' }, { status: 401 }),
      ),
    )

    const error = await apiRequest({ path: '/me' }).catch((e) => e)
    expect(error).toMatchObject({ code: 'UNAUTHORIZED', status: 401, requestId: 'req-2' })
  })

  it('超时中止请求并抛 TIMEOUT（不无限挂起）', async () => {
    vi.useFakeTimers()
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_url: string, init?: RequestInit) =>
          new Promise((_resolve, reject) => {
            init?.signal?.addEventListener('abort', () =>
              reject(new DOMException('Aborted', 'AbortError')),
            )
          }),
      ),
    )

    const pending = apiRequest({ path: '/slow', timeoutMs: 1_000, retries: 0 })
    const assertion = expect(pending).rejects.toMatchObject({ code: 'TIMEOUT' })
    await vi.advanceTimersByTimeAsync(1_000)
    await assertion
  })

  it('5xx 可重试，首次失败后第二次成功；总尝试次数受限', async () => {
    vi.useFakeTimers()
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ error: { code: 'INTERNAL', message: 'oops' } }, { status: 503 }))
      .mockResolvedValueOnce(okEnvelope({ ok: true }))
    vi.stubGlobal('fetch', fetchMock)

    const pending = apiRequest<{ ok: boolean }>({ path: '/health' })
    await vi.advanceTimersByTimeAsync(1_000)
    await expect(pending).resolves.toMatchObject({ data: { ok: true } })
    expect(fetchMock).toHaveBeenCalledTimes(1 + DEFAULT_RETRIES)
  })

  it('401 时用 refresh token 轮换并重试原请求一次', async () => {
    setSessionTokens('expired-access', 'refresh-1')
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(jsonResponse({ error: { code: 'UNAUTHORIZED', message: 'expired' } }, { status: 401 }))
      .mockResolvedValueOnce(okEnvelope({ access_token: 'new-access', refresh_token: 'refresh-2', expires_in: 900 }))
      .mockResolvedValueOnce(okEnvelope({ id: 'u1' }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(apiRequest({ path: '/me', retries: 0 })).resolves.toMatchObject({ data: { id: 'u1' } })
    expect(fetchMock).toHaveBeenCalledTimes(3)
    expect(getAccessToken()).toBe('new-access')
    expect(getRefreshToken()).toBe('refresh-2')
    const [, retryInit] = fetchMock.mock.calls[2] as [string, RequestInit]
    expect((retryInit.headers as Record<string, string>).Authorization).toBe('Bearer new-access')
  })

  it('keeps the session when refresh fails temporarily', async () => {
    setSessionTokens('access-1', 'refresh-1')
    for (const response of [
      jsonResponse({ error: { code: 'INTERNAL', message: 'down' } }, { status: 503 }),
      new Response('not-json', { status: 200 }),
    ]) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
      await expect(refreshAccessToken()).resolves.toBe(false)
      expect(getAccessToken()).toBe('access-1')
      expect(getRefreshToken()).toBe('refresh-1')
    }
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('network')))
    await expect(refreshAccessToken()).resolves.toBe(false)
    expect(getRefreshToken()).toBe('refresh-1')
  })

  it('clears the session only when refresh is definitively unauthorized', async () => {
    setSessionTokens('access-1', 'refresh-1')
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'UNAUTHORIZED', message: 'expired' } }, { status: 401 })))
    await expect(refreshAccessToken()).resolves.toBe(false)
    expect(getAccessToken()).toBeNull()
    expect(getRefreshToken()).toBeNull()
  })

  it('4xx 不重试；POST 无幂等键不重试', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(jsonResponse({ code: 'BAD_REQUEST', message: 'bad' }, { status: 400 }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(apiRequest({ path: '/bets', method: 'POST', body: {} })).rejects.toMatchObject({
      code: 'BAD_REQUEST',
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)

    fetchMock.mockClear()
    fetchMock.mockResolvedValue(jsonResponse({ code: 'INTERNAL', message: 'oops' }, { status: 500 }))
    await expect(apiRequest({ path: '/bets', method: 'POST', body: {} })).rejects.toMatchObject({
      code: 'INTERNAL',
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)

    fetchMock.mockClear()
    await expect(
      apiRequest({ path: '/bets', method: 'POST', body: {}, idempotencyKey: 'idem-1' }),
    ).rejects.toBeInstanceOf(ApiError)
    expect(fetchMock).toHaveBeenCalledTimes(1 + DEFAULT_RETRIES)
  })

  it('复用共享请求头校验，发送前拒绝非法幂等键', async () => {
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope({ ok: true }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(apiRequest({
      path: '/bets', method: 'POST', body: {}, idempotencyKey: 'bad\r\nkey',
    })).rejects.toThrow(/idempotency/i)
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('429 保留 Retry-After 供调用方退避', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(
      { code: 'RATE_LIMITED', message: 'too many requests' },
      { status: 429, headers: { 'Retry-After': '2' } },
    )))

    const error = await apiRequest({ path: '/me', retries: 0 }).catch((cause) => cause)
    expect(error).toMatchObject({ code: 'RATE_LIMITED', status: 429, retryAfterMs: 2_000 })
  })

  it('429 重试等待 Retry-After 而不是固定 300ms', async () => {
    vi.useFakeTimers()
    try {
      const fetchMock = vi.fn()
        .mockResolvedValueOnce(jsonResponse(
          { code: 'RATE_LIMITED', message: 'too many requests' },
          { status: 429, headers: { 'Retry-After': '2' } },
        ))
        .mockResolvedValueOnce(okEnvelope({ ok: true }))
      vi.stubGlobal('fetch', fetchMock)

      const pending = apiRequest({ path: '/me', retries: 1 })
      await vi.advanceTimersByTimeAsync(1_999)
      expect(fetchMock).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      await expect(pending).resolves.toMatchObject({ data: { ok: true } })
      expect(fetchMock).toHaveBeenCalledTimes(2)
    } finally {
      vi.useRealTimers()
    }
  })

  it('注入 Idempotency-Key 与 JSON Content-Type', async () => {
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope({ bet_id: 'B-1' }))
    vi.stubGlobal('fetch', fetchMock)

    await apiRequest({
      path: '/bets',
      method: 'POST',
      body: { amount: 1 },
      idempotencyKey: 'idem-42',
    })

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    const headers = init.headers as Record<string, string>
    expect(headers['Idempotency-Key']).toBe('idem-42')
    expect(headers['Content-Type']).toBe('application/json')
    expect(init.body).toBe(JSON.stringify({ amount: 1 }))
  })

  it('FormData 原样传递，不设置 Content-Type，并保留 Bearer 与幂等头', async () => {
    setAccessToken('tok-upload')
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope({ file_id: 'file-1' }))
    vi.stubGlobal('fetch', fetchMock)
    const form = new FormData()
    form.append('kind', 'front')
    form.append('file', new File(['image'], 'front.png', { type: 'image/png' }))

    await apiRequest({
      path: '/kyc/files',
      method: 'POST',
      body: form,
      idempotencyKey: 'idem-upload',
    })

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    const headers = init.headers as Record<string, string>
    expect(init.body).toBe(form)
    expect(headers['Content-Type']).toBeUndefined()
    expect(headers.Authorization).toBe('Bearer tok-upload')
    expect(headers['Idempotency-Key']).toBe('idem-upload')
  })

  it('外部 AbortSignal 中止时抛 ABORTED 且不重试', async () => {
    const controller = new AbortController()
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_url: string, init?: RequestInit) =>
          new Promise((_resolve, reject) => {
            init?.signal?.addEventListener('abort', () =>
              reject(new DOMException('Aborted', 'AbortError')),
            )
          }),
      ),
    )

    const pending = apiRequest({ path: '/bets/B-1', signal: controller.signal, retries: 3 })
    controller.abort()
    await expect(pending).rejects.toMatchObject({ code: 'ABORTED', retryable: false })
  })

  it('无 Bearer 时不带 Authorization 头', async () => {
    const fetchMock = vi.fn().mockResolvedValue(okEnvelope([]))
    vi.stubGlobal('fetch', fetchMock)

    await apiRequest({ path: '/banners' })

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect((init.headers as Record<string, string>).Authorization).toBeUndefined()
    expect(getAccessToken()).toBeNull()
  })
})
