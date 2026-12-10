import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { isDeepStrictEqual } from 'node:util'

const schemaPath = resolve(process.cwd(), 'src/lib/telemetry/schema.json')
const fallbackRoot = resolve(dirname(fileURLToPath(import.meta.url)), '../../../..')
const repositoryRoot = resolve(fallbackRoot)

function repoPath(relative) {
  return resolve(repositoryRoot, relative)
}

export function extractServerSchema(goSource) {
  const match = /telemetry-schema:start[\s\S]*?const telemetryServerSchema = `([\s\S]*?)`\s*\/\/ telemetry-schema:end/.exec(
    goSource,
  )
  if (!match) throw new Error('server schema markers not found in internal/report/telemetry.go')
  return JSON.parse(match[1])
}

export function validateSchemaShape(schema) {
  const errors = []
  if (!Number.isInteger(schema?.schema_version) || schema.schema_version < 1) {
    errors.push('schema_version must be a positive integer')
  }
  for (const key of ['event_id', 'event_name', 'device_id', 'session_id', 'ts_client']) {
    if (!schema?.required?.includes(key)) errors.push(`required list is missing ${key}`)
  }
  const events = schema?.events ?? {}
  for (const [name, definition] of Object.entries(events)) {
    if (name !== `${definition.object}_${definition.action}`) {
      errors.push(`event ${name} does not follow {object}_{action}`)
    }
    if (!Array.isArray(definition.attributes) || definition.attributes.length === 0) {
      errors.push(`event ${name} has no attributes`)
    }
    for (const attribute of definition.attributes) {
      if (schema.pii_keys.includes(attribute)) errors.push(`event ${name} exposes PII key ${attribute}`)
      if (schema.server_only.includes(attribute)) errors.push(`event ${name} accepts server-only ${attribute}`)
    }
  }
  for (const name of schema?.fund_events ?? []) {
    if (!events[name]) errors.push(`fund event ${name} is not defined`)
  }
  return errors
}

export function compareServerSchema(schema, serverSchema) {
  if (isDeepStrictEqual(schema, serverSchema)) return []
  return [`server schema drift: H5 schema.json and internal/report/telemetry.go disagree`]
}

export function validateMigration(schema, sql) {
  const valuesStart = sql.indexOf('VALUES')
  const conflictStart = sql.indexOf('ON CONFLICT')
  if (valuesStart < 0 || conflictStart < 0) return ['migration seed block not found']
  const block = sql.slice(valuesStart, conflictStart)
  const names = [...block.matchAll(/\('([^']+)',\s*\d+,/g)].map((match) => match[1])
  const errors = []
  for (const name of names) {
    if (!schema.events[name]) errors.push(`unexpected event in migration: ${name}`)
  }
  for (const name of Object.keys(schema.events)) {
    if (!names.includes(name)) errors.push(`migration missing seed for ${name}`)
  }
  return errors
}

export function validateH5Source(schema, source) {
  const errors = []
  for (const match of source.matchAll(/track\(\s*'([a-z][a-z0-9_]*)'/g)) {
    if (!schema.events[match[1]]) errors.push(`unknown event in H5 source: ${match[1]}`)
  }
  return errors
}

export function validateEvent(event, schema) {
  const errors = []
  if (!event || typeof event !== 'object') return ['event must be an object']
  if (!schema.events[event.event_name]) errors.push(`unknown event: ${event.event_name}`)
  if (event.schema_version !== schema.schema_version) errors.push('unsupported schema_version')
  for (const key of schema.required) {
    const value = key === 'schema_version' ? event.schema_version : event[key]
    if (value === undefined || value === null || value === '') errors.push(`missing required field: ${key}`)
  }
  if (!event.user_id && !event.anon_id) errors.push('user_id or anon_id is required')
  for (const key of schema.server_only) {
    if (Object.prototype.hasOwnProperty.call(event, key)) errors.push(`server-owned field: ${key}`)
  }
  const attributes = event.attributes
  if (!attributes || typeof attributes !== 'object' || Array.isArray(attributes)) {
    errors.push('attributes must be an object')
  } else {
    const allowed = schema.events[event.event_name]?.attributes ?? []
    for (const [key, value] of Object.entries(attributes)) {
      if (schema.pii_keys.includes(key)) errors.push(`PII attribute key: ${key}`)
      if (!allowed.includes(key)) errors.push(`unknown attribute: ${key}`)
      if (schema.pii_patterns.some((pattern) => new RegExp(pattern).test(JSON.stringify(value)))) {
        errors.push(`PII plaintext in attribute: ${key}`)
      }
    }
  }
  if (schema.pii_patterns.some((pattern) => new RegExp(pattern).test(JSON.stringify(event)))) {
    errors.push('PII plaintext is not allowed')
  }
  return errors
}

export function validateSources({ schema, goSource, migration, clientSource }) {
  return [
    ...validateSchemaShape(schema),
    ...compareServerSchema(schema, extractServerSchema(goSource)),
    ...validateMigration(schema, migration),
    ...validateH5Source(schema, clientSource),
  ]
}

function main() {
  const schema = JSON.parse(readFileSync(schemaPath, 'utf8'))
  const errors = validateSources({
    schema,
    goSource: readFileSync(repoPath('internal/report/telemetry.go'), 'utf8'),
    migration: readFileSync(repoPath('db/report/migrations/006_telemetry_schema.sql'), 'utf8'),
    clientSource: readFileSync(resolve(process.cwd(), 'src/lib/telemetry/client.ts'), 'utf8'),
  })
  if (errors.length > 0) {
    for (const error of errors) console.error(`telemetry schema: ${error}`)
    process.exitCode = 1
    return
  }
  console.log(`ok: telemetry schema validated (${Object.keys(schema.events).length} events, v${schema.schema_version})`)
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main()
