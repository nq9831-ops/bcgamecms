import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

import * as contract from '../src/index.ts'

const openapiPath = fileURLToPath(new URL('../../../contracts/fullend/openapi.yaml', import.meta.url))
const openapi = JSON.parse(execFileSync(
  'ruby',
  ['-ryaml', '-rjson', '-e', 'puts JSON.generate(YAML.load_file(ARGV.fetch(0)))', openapiPath],
  { encoding: 'utf8' },
))

function resolveRef(ref) {
  assert.ok(ref.startsWith('#/'), `unsupported external reference: ${ref}`)
  return ref.slice(2).split('/').reduce((value, part) => {
    const key = part.replaceAll('~1', '/').replaceAll('~0', '~')
    assert.ok(value && Object.hasOwn(value, key), `unresolved reference: ${ref}`)
    return value[key]
  }, openapi)
}

function walk(value, visit) {
  if (!value || typeof value !== 'object') return
  visit(value)
  for (const child of Object.values(value)) walk(child, visit)
}

function operation(path, method) {
  const operation = openapi.paths[path]?.[method]
  assert.ok(operation, `missing ${method.toUpperCase()} ${path}`)
  return operation
}

function parameterNames(path, method) {
  return (operation(path, method).parameters ?? []).map((parameter) => {
    const resolved = parameter.$ref ? resolveRef(parameter.$ref) : parameter
    return resolved.name
  })
}

test('all OpenAPI local references resolve', () => {
  walk(openapi, (value) => {
    if (typeof value.$ref === 'string') resolveRef(value.$ref)
  })
})

test('OpenAPI currency enum matches the Go ledger currency seed', () => {
  assert.deepEqual(openapi.components.schemas.Currency.enum, ['CNY', 'USD', 'USDT'])
})

test('deposit documents idempotent replay and conflicting payloads', () => {
  const responses = operation('/deposits', 'post').responses
  assert.ok(responses['201'])
  assert.ok(responses['409'])
  assert.equal(responses['409'].$ref, '#/components/responses/Conflict')
  assert.ok(parameterNames('/deposits', 'post').includes('Idempotency-Key'))
})

test('withdrawal requires a server-priced method and never accepts a client fee', () => {
  const schema = openapi.components.schemas.CreateWithdrawalRequest
  assert.ok(schema.required.includes('method_id'))
  assert.ok(schema.required.includes('payee_id'))
  assert.equal(schema.required.includes('fee_minor'), false)
  assert.equal(Object.hasOwn(schema.properties, 'fee_minor'), false)
  assert.equal(schema.additionalProperties, false)
  assert.equal(schema.properties.method_id.minLength, 1)
})

test('DecimalOdds schema accepts positive decimals and rejects zero', () => {
  const pattern = new RegExp(openapi.components.schemas.DecimalOdds.pattern)
  for (const odds of ['0.01', '1', '1.95', '0002.500']) assert.equal(pattern.test(odds), true, odds)
  for (const odds of ['0', '0.0', '000.000', '-1', '1e3']) assert.equal(pattern.test(odds), false, odds)
})

test('429 documents the retry and rate-limit headers emitted by Go', () => {
  const response = resolveRef('#/components/responses/RateLimited')
  assert.deepEqual(Object.keys(response.headers).sort(), [
    'Retry-After',
    'X-RateLimit-Limit',
    'X-RateLimit-Remaining',
    'X-RateLimit-Reset',
    'X-Request-Id',
  ])
  assert.equal(resolveRef(response.headers['Retry-After'].$ref).schema.type, 'integer')
  assert.equal(resolveRef(response.headers['X-RateLimit-Limit'].$ref).schema.type, 'integer')
  assert.equal(resolveRef(response.headers['X-RateLimit-Remaining'].$ref).schema.type, 'integer')
  assert.equal(resolveRef(response.headers['X-RateLimit-Reset'].$ref).schema.type, 'integer')
})

test('OpenAPI and TypeScript share the authentication idempotency exceptions', () => {
  assert.deepEqual(openapi['x-idempotency-key-exempt-operations'], contract.IDEMPOTENCY_KEY_EXEMPT_OPERATIONS)
  const documentedExceptions = []
  for (const path of Object.values(openapi.paths)) {
    for (const [method, item] of Object.entries(path)) {
      if (!item?.operationId || ['get', 'head', 'options', 'trace'].includes(method)) continue
      const hasKey = (item.parameters ?? []).some((parameter) => (
        (parameter.$ref ? resolveRef(parameter.$ref) : parameter).name === 'Idempotency-Key'
      ))
      if (!hasKey) documentedExceptions.push(item.operationId)
    }
  }
  assert.deepEqual(documentedExceptions.sort(), [...contract.IDEMPOTENCY_KEY_EXEMPT_OPERATIONS].sort())
})
