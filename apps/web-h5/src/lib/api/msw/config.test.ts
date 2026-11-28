import { describe, expect, it } from 'vitest'
import { mockWorkerOptions, shouldStartMockWorker } from './config'

describe('browser MSW mode', () => {
  it('runs remoteApi through MSW with the independent enable switch', () => {
    expect(shouldStartMockWorker({ dev: true, useMock: 'false', enableMsw: 'true' })).toBe(true)
  })

  it.each([
    [{ dev: true, useMock: undefined, enableMsw: undefined }, true],
    [{ dev: true, useMock: 'true', enableMsw: undefined }, true],
    [{ dev: true, useMock: 'false', enableMsw: undefined }, false],
    [{ dev: false, useMock: 'true', enableMsw: 'true' }, false],
  ] as const)('preserves existing mock/real-remote selection for %j', (env, expected) => {
    expect(shouldStartMockWorker(env)).toBe(expected)
  })

  it('fails on unhandled requests', () => {
    expect(mockWorkerOptions.onUnhandledFrame).toBe('error')
  })
})
