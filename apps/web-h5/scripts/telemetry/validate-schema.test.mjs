import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import {
  compareServerSchema,
  extractServerSchema,
  validateEvent,
  validateH5Source,
  validateMigration,
  validateSchemaShape,
  validateSources,
} from './validate-schema.mjs'

const root = resolve(process.cwd(), '../..')
const read = (relative) => readFileSync(resolve(root, relative), 'utf8')
const schema = JSON.parse(read('apps/web-h5/src/lib/telemetry/schema.json'))
const goSource = read('internal/report/telemetry.go')
const migration = read('db/report/migrations/006_telemetry_schema.sql')
const clientSource = read('apps/web-h5/src/lib/telemetry/client.ts')

function validEvent(name = 'bet_submit', overrides = {}) {
  return {
    event_id: 'evt-1',
    event_name: name,
    schema_version: 1,
    device_id: 'dev-1',
    session_id: 'sess-1',
    ts_client: '2026-12-10T12:00:00Z',
    page: '/bets',
    module: 'betslip',
    platform: 'h5',
    app_version: '1.2.3',
    locale: 'zh-CN',
    currency: 'CNY',
    user_id: 'u-1',
    attributes: { outcome: 'submit' },
    ...overrides,
  }
}

describe('telemetry schema CI', () => {
  it('accepts the committed schema and all three sources', () => {
    expect(validateSchemaShape(schema)).toEqual([])
    expect(compareServerSchema(schema, extractServerSchema(goSource))).toEqual([])
    expect(validateMigration(schema, migration)).toEqual([])
    expect(validateH5Source(schema, clientSource)).toEqual([])
    expect(validateSources({ schema, goSource, migration, clientSource })).toEqual([])
  })

  it('fails when a required field is missing', () => {
    const event = validEvent()
    delete event.currency
    expect(validateEvent(event, schema).some((error) => error.includes('currency'))).toBe(true)
  })

  it('fails on PII plaintext and PII attribute keys', () => {
    expect(validateEvent(validEvent('bet_submit', { attributes: { phone: '13800001111' } }), schema)).toEqual(
      expect.arrayContaining([expect.stringContaining('PII')]),
    )
    expect(
      validateEvent(validEvent('bet_submit', { attributes: { outcome: 'call 13800001111' } }), schema),
    ).toEqual(expect.arrayContaining([expect.stringContaining('PII')]))
  })

  it('fails on unknown event names and unknown attributes', () => {
    expect(validateEvent(validEvent('unknown_action'), schema)).toEqual(
      expect.arrayContaining([expect.stringContaining('unknown event')]),
    )
    expect(validateEvent(validEvent('bet_submit', { attributes: { surprise: 1 } }), schema)).toEqual(
      expect.arrayContaining([expect.stringContaining('unknown attribute')]),
    )
  })

  it('fails when the Go whitelist drifts from the H5 schema', () => {
    const drifted = structuredClone(extractServerSchema(goSource))
    delete drifted.events.cms_content_close
    expect(compareServerSchema(schema, drifted).join(' ')).toContain('drift')
  })

  it('fails on unknown event names used by H5 source', () => {
    expect(validateH5Source(schema, "client.track('mystery_event', {})")).toEqual(
      expect.arrayContaining([expect.stringContaining('unknown event')]),
    )
  })

  it('fails when migration seeds are incomplete', () => {
    expect(validateMigration(schema, migration.replace('cms_content_close', 'legacy_event'))).toEqual(
      expect.arrayContaining([expect.stringContaining('legacy_event')]),
    )
  })
})
