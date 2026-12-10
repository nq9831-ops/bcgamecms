export type TelemetryAttributeValue = string | number | boolean | null

export interface TelemetryIdentity {
  userId?: string
  anonId?: string
  deviceId: string
  sessionId: string
  locale: string
  currency: string
  appVersion: string
  platform?: string
}

export interface TelemetryPageContext {
  page: string
  module: string
}

export interface TelemetryEventInput {
  event_id: string
  event_name: string
  schema_version: number
  device_id: string
  session_id: string
  ts_client: string
  page: string
  module: string
  platform: string
  app_version: string
  locale: string
  currency: string
  user_id?: string
  anon_id?: string
  attributes: Record<string, TelemetryAttributeValue>
}

export interface TelemetryClientOptions {
  endpoint: string
  identity: TelemetryIdentity | (() => TelemetryIdentity)
  context?: TelemetryPageContext | (() => TelemetryPageContext)
  batchSize?: number
  maxQueue?: number
  maxRetries?: number
  retryBaseMs?: number
  flushIntervalMs?: number
  autoFlush?: boolean
  fetch?: typeof globalThis.fetch
  randomId?: () => string
}
