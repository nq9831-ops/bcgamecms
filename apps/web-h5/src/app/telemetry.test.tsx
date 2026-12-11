import { render } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { TelemetryProvider } from './telemetry'
import { useTelemetry, type TelemetryClientLike } from './telemetry-context'
import type { TelemetryAttributeValue, TelemetryClientOptions } from '../lib/telemetry'

function Probe() {
  const telemetry = useTelemetry()
  return (
    <button
      type="button"
      onClick={() => telemetry.track('promo_impression', { campaign_id: 'c1', promo_id: 'p1' })}
    >
      emit
    </button>
  )
}

describe('H5 telemetry provider', () => {
  it('is a no-op by default (ingest route not mounted publicly)', () => {
    const factory = vi.fn(() => ({
      track: () => 'x',
      flush: async () => {},
      dispose: () => {},
    }))
    render(
      <TelemetryProvider
        options={{
          identity: {
            deviceId: 'd',
            sessionId: 's',
            locale: 'zh-CN',
            currency: 'CNY',
            appVersion: '1',
          },
          clientFactory: factory,
        }}
      >
        <Probe />
      </TelemetryProvider>,
    )
    // enabled is explicitly unspecified and env is unset in tests → disabled.
    expect(factory).not.toHaveBeenCalled()
  })

  it('constructs the client with an injected identity only when enabled', () => {
    const track = vi.fn((_name: string, _attrs?: Record<string, TelemetryAttributeValue>) => 'id')
    const factory = vi.fn(
      (_options: TelemetryClientOptions): TelemetryClientLike => ({
        track,
        flush: async () => {},
        dispose: () => {},
      }),
    )
    const identity = {
      userId: 'u-1',
      deviceId: 'd-1',
      sessionId: 's-1',
      locale: 'zh-CN',
      currency: 'CNY',
      appVersion: '1.0',
    }
    render(
      <TelemetryProvider options={{ enabled: true, identity, clientFactory: factory }}>
        <Probe />
      </TelemetryProvider>,
    )
    expect(factory).toHaveBeenCalledTimes(1)
    const ctorOptions = factory.mock.calls[0]![0]
    expect(ctorOptions.identity).toEqual(identity)
    expect(ctorOptions.endpoint).toBe('/v1/telemetry/events')
  })
})
