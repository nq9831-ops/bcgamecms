import { afterEach, describe, expect, it, vi } from 'vitest'
import { registerServiceWorker } from './registerServiceWorker'

function stubServiceWorker(supported: boolean) {
  const register = vi.fn().mockResolvedValue({})
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: supported ? { serviceWorker: { register } } : {},
  })
  return register
}

afterEach(() => {
  vi.unstubAllEnvs()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('production service-worker registration', () => {
  it('does not register in development', () => {
    vi.stubEnv('PROD', false)
    const register = stubServiceWorker(true)

    registerServiceWorker()
    window.dispatchEvent(new Event('load'))

    expect(register).not.toHaveBeenCalled()
  })

  it('does not register when the browser lacks service-worker support', () => {
    vi.stubEnv('PROD', true)
    stubServiceWorker(false)
    const addListener = vi.spyOn(window, 'addEventListener')

    registerServiceWorker()

    expect(addListener).not.toHaveBeenCalledWith('load', expect.any(Function))
  })

  it('registers the static-only worker after the production page loads', () => {
    vi.stubEnv('PROD', true)
    const register = stubServiceWorker(true)

    registerServiceWorker()
    expect(register).not.toHaveBeenCalled()
    window.dispatchEvent(new Event('load'))

    expect(register).toHaveBeenCalledWith('/sw.js')
  })

  it('keeps bootstrap alive when registration is rejected', async () => {
    vi.stubEnv('PROD', true)
    const register = stubServiceWorker(true)
    register.mockRejectedValue(new Error('registration unavailable'))

    registerServiceWorker()
    window.dispatchEvent(new Event('load'))
    await Promise.resolve()

    expect(register).toHaveBeenCalledWith('/sw.js')
  })
})
