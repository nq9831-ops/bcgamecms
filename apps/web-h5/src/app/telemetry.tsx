import { useEffect, useMemo, type ReactNode } from 'react'
import { TelemetryClient } from '../lib/telemetry'
import {
  TelemetryContext,
  NOOP_TELEMETRY,
  type TelemetryBindingOptions,
  type TelemetryClientLike,
} from './telemetry-context'

/**
 * Opt-in H5 telemetry binding.
 *
 * The ingest route (/v1/telemetry/events) requires an authenticated context and
 * is intentionally not mounted on the public gateway (roadmap §22). Therefore
 * telemetry is DISABLED by default: it only becomes active when
 * VITE_TELEMETRY_ENABLED === 'true' AND an identity is supplied by the caller.
 * No tenant/user identity is ever read from the query string.
 */
function envEnabled(): boolean {
  return import.meta.env.VITE_TELEMETRY_ENABLED === 'true'
}

export function TelemetryProvider({
  children,
  options,
}: {
  children: ReactNode
  options?: TelemetryBindingOptions
}) {
  const client = useMemo<TelemetryClientLike>(() => {
    const enabled = options?.enabled ?? envEnabled()
    if (!enabled || !options?.identity) return NOOP_TELEMETRY
    const factory =
      options.clientFactory ??
      ((ctor: ConstructorParameters<typeof TelemetryClient>[0]) => new TelemetryClient(ctor))
    return factory({
      endpoint: options.endpoint ?? '/v1/telemetry/events',
      identity: options.identity,
      context: options.context,
      batchSize: options.batchSize,
      flushIntervalMs: options.flushIntervalMs ?? 15_000,
    })
  }, [options])

  // Best-effort flush on unmount; failures are swallowed by the client.
  useEffect(() => () => client.dispose(), [client])

  return <TelemetryContext.Provider value={client}>{children}</TelemetryContext.Provider>
}
