import rawSchema from './schema.json'
import type { TelemetryAttributeValue, TelemetryEventInput } from './types'

interface TelemetryEventDefinition {
  object: string
  action: string
  critical: boolean
  attributes: readonly string[]
}

export interface TelemetrySchema {
  schema_version: number
  required: readonly string[]
  identity: { one_of: readonly string[] }
  common_attributes: readonly string[]
  server_only: readonly string[]
  fund_events: readonly string[]
  pii_keys: readonly string[]
  pii_patterns: readonly string[]
  events: Record<string, TelemetryEventDefinition>
}

export const telemetrySchema = rawSchema as TelemetrySchema

const piiPatterns = telemetrySchema.pii_patterns.map((pattern) => new RegExp(pattern))

export function isKnownTelemetryEvent(name: string): boolean {
  return Object.prototype.hasOwnProperty.call(telemetrySchema.events, name)
}

export function telemetryEventAttributes(name: string): readonly string[] {
  return telemetrySchema.events[name]?.attributes ?? []
}

export function isFundEvent(name: string): boolean {
  return telemetrySchema.fund_events.includes(name)
}

function isScalar(value: unknown): value is TelemetryAttributeValue {
  return value === null || ['string', 'number', 'boolean'].includes(typeof value)
}

/** Client-side mirror of the server whitelist; the server remains authoritative. */
export function validateTelemetryEvent(event: TelemetryEventInput): string[] {
  const errors: string[] = []
  if (!isKnownTelemetryEvent(event.event_name)) errors.push(`unknown event: ${event.event_name}`)
  if (event.schema_version !== telemetrySchema.schema_version) {
    errors.push(`unsupported schema_version: ${event.schema_version}`)
  }
  for (const key of telemetrySchema.required) {
    const value = key === 'schema_version' ? event.schema_version : (event as unknown as Record<string, unknown>)[key]
    if (value === undefined || value === null || value === '') errors.push(`missing required field: ${key}`)
  }
  if (!event.user_id && !event.anon_id) errors.push('user_id or anon_id is required')
  for (const key of telemetrySchema.server_only) {
    if (Object.prototype.hasOwnProperty.call(event, key)) errors.push(`server-owned field: ${key}`)
  }
  if (!event.attributes || typeof event.attributes !== 'object') {
    errors.push('attributes must be an object')
  } else {
    for (const [key, value] of Object.entries(event.attributes)) {
      if (telemetrySchema.pii_keys.includes(key)) errors.push(`PII attribute key: ${key}`)
      if (!telemetryEventAttributes(event.event_name).includes(key)) errors.push(`unknown attribute: ${key}`)
      if (!isScalar(value)) errors.push(`attribute must be scalar: ${key}`)
    }
  }
  if (piiPatterns.some((pattern) => pattern.test(JSON.stringify(event)))) errors.push('PII plaintext is not allowed')
  return errors
}
