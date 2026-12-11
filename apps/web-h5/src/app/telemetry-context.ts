import { createContext, useContext } from 'react'
import type {
  TelemetryAttributeValue,
  TelemetryClientOptions,
  TelemetryPageContext,
} from '../lib/telemetry'

/** The minimal surface the app uses; TelemetryClient satisfies it. */
export interface TelemetryClientLike {
  track(
    name: string,
    attributes?: Record<string, TelemetryAttributeValue>,
    pageContext?: TelemetryPageContext,
  ): string
  flush(): Promise<void>
  dispose(): void
}

export const NOOP_TELEMETRY: TelemetryClientLike = {
  track: () => '',
  flush: async () => {},
  dispose: () => {},
}

export const TelemetryContext = createContext<TelemetryClientLike>(NOOP_TELEMETRY)

/** Returns the active telemetry client, or a no-op when telemetry is disabled. */
export function useTelemetry(): TelemetryClientLike {
  return useContext(TelemetryContext)
}

export type TelemetryBindingOptions = {
  /** Hard switch. Defaults to the VITE_TELEMETRY_ENABLED build env. */
  enabled?: boolean
  endpoint?: string
  identity: TelemetryClientOptions['identity']
  context?: TelemetryPageContext
  batchSize?: number
  flushIntervalMs?: number
  /** Injectable client factory, primarily for tests. */
  clientFactory?: (options: TelemetryClientOptions) => TelemetryClientLike
}
