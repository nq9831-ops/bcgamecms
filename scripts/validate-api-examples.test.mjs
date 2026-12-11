import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import {
  parseContractOperations,
  parseExampleHeadings,
  validateApiExamples,
  resolveRoot,
} from './validate-api-examples.mjs'

const root = fileURLToPath(new URL('../', import.meta.url))
const cli = path.join(root, 'scripts/validate-api-examples.mjs')

const contract = `openapi: 3.1.0
info:
  title: fixture contract
servers:
  - url: /v1
security:
  - bearerAuth: []
paths:
  /ping:
    get:
      operationId: getPing
      summary: Read a ping.
      description: >-
        Folded block scalars inside an operation are skipped by the reader.
      responses:
        '200':
          description: OK
    post:
      operationId: postPing
      parameters:
        - $ref: '#/components/parameters/RequestId'
  /ping/{id}:
    get:
      operationId: getPingById
components:
  schemas: {}
`

const doc = `# API examples

### GET /v1/ping

Some prose.

\`\`\`bash
### GET /v1/not-a-heading
\`\`\`

### POST /v1/ping
### GET /v1/ping/{id}
`

function fixture(t, contractSource = contract, docSource = doc) {
  const dir = mkdtempSync(path.join(tmpdir(), 'api-examples-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(path.join(dir, 'contracts/fullend'), { recursive: true })
  mkdirSync(path.join(dir, 'docs'), { recursive: true })
  writeFileSync(path.join(dir, 'contracts/fullend/openapi.yaml'), contractSource)
  writeFileSync(path.join(dir, 'docs/api-examples.md'), docSource)
  return dir
}

function runCli(dir) {
  const result = spawnSync(process.execPath, [cli, ...(dir ? [dir] : [])], { encoding: 'utf8' })
  let summary = null
  try {
    summary = JSON.parse(result.stdout)
  } catch {
    // A nonzero exit without a JSON summary is asserted by the caller.
  }
  return { ...result, summary }
}

function hasViolation(violations, pattern) {
  return violations.some((violation) => pattern.test(violation))
}

test('contract reader extracts paths and operations in order', () => {
  const parsed = parseContractOperations(contract)
  assert.equal(parsed.prefix, '/v1')
  assert.deepEqual(parsed.paths, ['/v1/ping', '/v1/ping/{id}'])
  assert.deepEqual(parsed.operations, [
    { method: 'GET', path: '/v1/ping' },
    { method: 'POST', path: '/v1/ping' },
    { method: 'GET', path: '/v1/ping/{id}' },
  ])
})

test('heading reader ignores fenced code and reports format errors', () => {
  assert.deepEqual(parseExampleHeadings(doc).map(({ method, path: p }) => `${method} ${p}`), [
    'GET /v1/ping',
    'POST /v1/ping',
    'GET /v1/ping/{id}',
  ])
  assert.equal(parseExampleHeadings('### get /v1/ping')[0].errors.length, 1)
  assert.match(parseExampleHeadings('### get /v1/ping')[0].errors[0], /uppercase/i)
  assert.match(parseExampleHeadings('### GET /ping')[0].errors[0], /prefix/i)
  assert.match(parseExampleHeadings('### GET /v1/ping extra')[0].errors[0], /heading must be/)
  assert.match(parseExampleHeadings('### FETCH /v1/ping')[0].errors[0], /unsupported HTTP method/)
})

test('full coverage passes with a zero-exit JSON summary', (t) => {
  const summary = validateApiExamples(contract, doc)
  assert.deepEqual(summary, { paths: 2, operations: 3, covered: 3, violations: [] })
  const result = runCli(fixture(t))
  assert.equal(result.status, 0, result.stderr + result.stdout)
  assert.deepEqual(result.summary, summary)
})

test('missing section is a violation and exits 1', (t) => {
  const incomplete = doc.replace('### POST /v1/ping\n', '')
  const summary = validateApiExamples(contract, incomplete)
  assert.equal(summary.covered, 2)
  assert.ok(hasViolation(summary.violations, /missing_section: POST \/v1\/ping/))
  const result = runCli(fixture(t, contract, incomplete))
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /missing_section/))
})

test('extra section is a violation and exits 1', (t) => {
  const extra = `${doc}### DELETE /v1/ping\n`
  const summary = validateApiExamples(contract, extra)
  assert.equal(summary.covered, 3)
  assert.ok(hasViolation(summary.violations, /extra_section: DELETE \/v1\/ping/))
  const result = runCli(fixture(t, contract, extra))
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /extra_section/))
})

test('lowercase method is a violation and exits 1', (t) => {
  const bad = doc.replace('### GET /v1/ping\n', '### get /v1/ping\n')
  const summary = validateApiExamples(contract, bad)
  assert.equal(summary.covered, 2)
  assert.ok(hasViolation(summary.violations, /invalid_heading:.*uppercase/i))
  assert.ok(hasViolation(summary.violations, /missing_section: GET \/v1\/ping/))
  const result = runCli(fixture(t, contract, bad))
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /uppercase/i))
})

test('wrong path prefix is a violation and exits 1', (t) => {
  const bad = doc.replace('### GET /v1/ping/{id}', '### GET /ping/{id}')
  const summary = validateApiExamples(contract, bad)
  assert.equal(summary.covered, 2)
  assert.ok(hasViolation(summary.violations, /invalid_heading:.*prefix/i))
  assert.ok(hasViolation(summary.violations, /missing_section: GET \/v1\/ping\/\{id\}/))
  const result = runCli(fixture(t, contract, bad))
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /prefix/i))
})

test('duplicate sections are reported', () => {
  const duplicate = `${doc}### GET /v1/ping\n`
  assert.ok(hasViolation(validateApiExamples(contract, duplicate).violations, /duplicate_section/))
})

test('empty document covers nothing and exits 1', (t) => {
  const summary = validateApiExamples(contract, '')
  assert.deepEqual(summary, {
    paths: 2,
    operations: 3,
    covered: 0,
    violations: [
      'missing_section: GET /v1/ping',
      'missing_section: POST /v1/ping',
      'missing_section: GET /v1/ping/{id}',
    ],
  })
  const result = runCli(fixture(t, contract, ''))
  assert.equal(result.status, 1)
  assert.equal(result.summary.covered, 0)
})

test('unsupported YAML features fail closed', () => {
  const cases = [
    ['servers anchor', contract.replace('  - url: /v1', '  - url: &prefix /v1'), /unsupported YAML anchor|server prefix/],
    ['anchor in paths', contract.replace('  /ping:', '  /ping: &ping'), /unsupported|paths entry/],
    ['alias in paths', contract.replace('  /ping:', '  /ping: *ping'), /unsupported|paths entry/],
    ['tag in paths', contract.replace('  /ping:', '  /ping: !custom'), /unsupported|paths entry/],
    ['merge key', contract.replace('      operationId: getPing', '      <<: *defaults'), /unsupported YAML mapping/],
    ['document marker', contract.replace('components:', '---\ncomponents:'), /unsupported YAML feature/],
    ['tab indentation', contract.replace('    get:', '\tget:'), /tabs are not supported/],
    ['odd indentation', contract.replace('    get:', '     get:'), /two spaces/],
    ['duplicate path key', contract.replace('  /ping/{id}:', '  /ping:'), /duplicate path key/],
    ['inline operation value', contract.replace('    post:', '    post: {operationId: postPing}'), /unsupported path item entry/],
    ['unsupported path item key', contract.replace('    post:', '    x-extra:'), /unsupported path item key/],
    ['quoted path key', contract.replace('  /ping:', '  "/ping":'), /unsupported paths entry/],
    ['missing paths', 'openapi: 3.1.0\nservers:\n  - url: /v1\n', /expected exactly one top-level paths/],
    ['missing servers', contract.replace('servers:\n  - url: /v1\n', ''), /servers\[0\]\.url is missing/],
    ['wrong prefix', contract.replace('  - url: /v1', '  - url: /v2'), /unsupported server prefix/],
    ['empty contract', '', /contract is empty/],
    ['no operations', 'servers:\n  - url: /v1\npaths:\n  /empty:\n    summary:\n', /paths mapping contains no operations/],
  ]
  for (const [name, source, expected] of cases) {
    assert.throws(() => parseContractOperations(source), expected, name)
    assert.ok(hasViolation(validateApiExamples(source, doc).violations, /contract_parse_failed/), name)
  }
})

test('contract parse failure surfaces as a violation with a nonzero CLI exit', (t) => {
  const broken = contract.replace('  - url: /v1', '  - url: &prefix /v1')
  const result = runCli(fixture(t, broken, doc))
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /contract_parse_failed/))
})

test('missing document file fails closed', (t) => {
  const dir = fixture(t)
  rmSync(path.join(dir, 'docs/api-examples.md'))
  const result = runCli(dir)
  assert.equal(result.status, 1)
  assert.ok(hasViolation(result.summary.violations, /doc_read_failed/))
})

test('optional root argument supports positional and --root forms', () => {
  assert.equal(resolveRoot([]), path.join(root, '/'))
  assert.equal(resolveRoot(['/tmp/fixture']), '/tmp/fixture')
  assert.equal(resolveRoot(['--root', '/tmp/fixture']), '/tmp/fixture')
  assert.throws(() => resolveRoot(['--bogus', '/tmp/fixture']), /usage:/)
  assert.throws(() => resolveRoot(['a', 'b', 'c']), /usage:/)
})
