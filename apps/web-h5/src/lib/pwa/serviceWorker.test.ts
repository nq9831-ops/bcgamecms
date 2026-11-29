// @vitest-environment node
/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { describe, expect, it, vi } from 'vitest'

const workerSource = readFileSync(new URL('../../../public/sw.js', import.meta.url), 'utf8')

type WorkerEvent = { waitUntil: (promise: Promise<unknown>) => void }
type Handler = (event: unknown) => void

function createWorker() {
  const handlers = new Map<string, Handler>()
  const response = { ok: true, status: 200, clone: vi.fn() }
  response.clone.mockReturnValue(response)
  const cache = {
    addAll: vi.fn().mockResolvedValue(undefined),
    match: vi.fn().mockResolvedValue(undefined),
    put: vi.fn().mockResolvedValue(undefined),
  }
  const fetchMock = vi.fn().mockResolvedValue(response)
  const skipWaiting = vi.fn()
  const claim = vi.fn()
  const open = vi.fn().mockResolvedValue(cache)
  const keys = vi.fn().mockResolvedValue([])
  const remove = vi.fn().mockResolvedValue(true)

  runInNewContext(workerSource, {
    URL,
    caches: { open, keys, delete: remove },
    fetch: fetchMock,
    self: {
      location: { origin: 'https://bcgame.test' },
      addEventListener: (type: string, handler: Handler) => handlers.set(type, handler),
      skipWaiting,
      clients: { claim },
    },
  })

  return { handlers, cache, fetchMock, skipWaiting, claim, open, keys, remove, response }
}

async function dispatch(handler: Handler | undefined, event: object) {
  let pending: Promise<unknown> = Promise.resolve()
  handler?.({
    ...event,
    waitUntil: (promise: Promise<unknown>) => { pending = promise },
  } as WorkerEvent)
  await pending
}

describe('static-only service worker', () => {
  it('precaches the app shell, manifest and local icons without API routes', async () => {
    const worker = createWorker()

    await dispatch(worker.handlers.get('install'), {})

    expect(worker.cache.addAll).toHaveBeenCalledWith([
      '/',
      '/favicon.svg',
      '/manifest.webmanifest',
      '/icons/icon-192.png',
      '/icons/icon-512.png',
    ])
    expect(worker.skipWaiting).toHaveBeenCalledOnce()
  })

  it('serves cached build assets without hitting the network', async () => {
    const worker = createWorker()
    const cached = { ok: true, status: 200 }
    worker.cache.match.mockResolvedValue(cached)
    let result: unknown

    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'GET', mode: 'cors', url: 'https://bcgame.test/assets/app-123.js' },
      respondWith: (promise: Promise<unknown>) => { result = promise },
    })
    const value = await result

    expect(value).toBe(cached)
    expect(worker.fetchMock).not.toHaveBeenCalled()
  })

  it('caches a successful static asset response but never caches API responses', async () => {
    const worker = createWorker()
    const request = { method: 'GET', mode: 'cors', url: 'https://bcgame.test/assets/app-123.js' }
    let staticResult: Promise<unknown> = Promise.resolve()
    await dispatch(worker.handlers.get('fetch'), {
      request,
      respondWith: (promise: Promise<unknown>) => { staticResult = promise },
    })
    await staticResult
    expect(worker.cache.put).toHaveBeenCalledWith(request, worker.response)

    worker.cache.put.mockClear()
    const respondWith = vi.fn()
    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'GET', mode: 'cors', url: 'https://bcgame.test/v1/wallet/summary' },
      respondWith,
    })
    expect(respondWith).not.toHaveBeenCalled()
    expect(worker.cache.put).not.toHaveBeenCalled()
  })

  it('refreshes the cached app shell after a successful navigation', async () => {
    const worker = createWorker()
    let result: Promise<unknown> = Promise.resolve()

    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'GET', mode: 'navigate', url: 'https://bcgame.test/' },
      respondWith: (promise: Promise<unknown>) => { result = promise },
    })

    expect(await result).toBe(worker.response)
    expect(worker.cache.put).toHaveBeenCalledWith('/', worker.response)
  })

  it('falls back to the cached app shell only when a navigation cannot reach the network', async () => {
    const worker = createWorker()
    const shell = { ok: true, status: 200 }
    worker.cache.match.mockImplementation((url: string) =>
      Promise.resolve(url === '/' ? shell : undefined),
    )
    worker.fetchMock.mockRejectedValue(new Error('offline'))
    let result: Promise<unknown> = Promise.resolve()

    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'GET', mode: 'navigate', url: 'https://bcgame.test/table/baccarat-01' },
      respondWith: (promise: Promise<unknown>) => { result = promise },
    })

    expect(await result).toBe(shell)
  })

  it('ignores mutations and cross-origin requests', async () => {
    const worker = createWorker()
    const respondWith = vi.fn()

    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'POST', mode: 'cors', url: 'https://bcgame.test/v1/games/bets' },
      respondWith,
    })
    await dispatch(worker.handlers.get('fetch'), {
      request: { method: 'GET', mode: 'cors', url: 'https://cdn.example.test/assets/app.js' },
      respondWith,
    })

    expect(respondWith).not.toHaveBeenCalled()
    expect(worker.fetchMock).not.toHaveBeenCalled()
    expect(worker.cache.put).not.toHaveBeenCalled()
  })
})
