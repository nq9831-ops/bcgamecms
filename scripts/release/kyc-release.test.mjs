import test from 'node:test'
import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { validateReleaseEnvironment } from './kyc-release.mjs'

const root = fileURLToPath(new URL('../../', import.meta.url))
const cli = path.join(root, 'scripts/release/kyc-release.mjs')
const indexKey = '5a'.repeat(32)
const encryptionKey = Buffer.alloc(32, 7).toString('base64')
const secret = 'release-test-secret-value'

function validEnv(overrides = {}) {
  return {
    AUTH_DATABASE_URL: `postgres://user:${secret}@db/auth?sslmode=require`,
    KYC_INDEX_KEY: indexKey,
    PII_ENCRYPTION_KEYS: `v1:${encryptionKey}`,
    COMPLIANCE_MAX_PER_TX_MINOR: '10000',
    COMPLIANCE_MAX_DAILY_MINOR: '50000',
    ...overrides,
  }
}

function fakeTools(t, { applied = 't', fail = '', requirePGEnv = false } = {}) {
  const dir = mkdtempSync(path.join(tmpdir(), 'kyc-release-tools-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const log = path.join(dir, 'calls')
  const appliedMarker = path.join(dir, 'applied')
  for (const name of ['psql', 'kubectl']) {
    const file = path.join(dir, name)
    writeFileSync(file, `#!/bin/sh
printf '%s %s\\n' '${name}' "$*" >> "$CALL_LOG"
if [ '${name}' = '${fail}' ]; then exit 9; fi
if [ '${name}' = psql ]; then
  if [ '${requirePGEnv}' = true ] && { [ "$PGDATABASE" != auth ] || [ "$PGHOST" != db ] || [ "$PGUSER" != user ] || [ "$PGPASSWORD" != '${secret}' ]; }; then exit 8; fi
  case "$*" in
    *"-f "*) touch "$APPLIED_MARKER"; exit 0 ;;
    *) if [ -f "$APPLIED_MARKER" ]; then printf 't\\n'; else printf '%s\\n' "$MIGRATION_APPLIED"; fi ;;
  esac
fi
exit 0
`)
    chmodSync(file, 0o755)
  }
  return { dir, log, applied, appliedMarker }
}

function run(args, env, tools) {
  return spawnSync(process.execPath, [cli, ...args], {
    encoding: 'utf8',
    env: { ...process.env, ...env, CALL_LOG: tools.log, APPLIED_MARKER: tools.appliedMarker, MIGRATION_APPLIED: tools.applied, PATH: `${tools.dir}:${process.env.PATH}` },
  })
}

test('release environment accepts the exact key formats used by Go', () => {
  assert.deepEqual(validateReleaseEnvironment(validEnv()), [])
  assert.deepEqual(validateReleaseEnvironment(validEnv({ KYC_INDEX_KEY: Buffer.alloc(32, 3).toString('base64') })), [])
})

test('release environment rejects missing or malformed secrets without echoing values', () => {
  const cases = [
    { KYC_INDEX_KEY: '' },
    { KYC_INDEX_KEY: 'bad-key' },
    { KYC_INDEX_KEY: '5a'.repeat(31) },
    { PII_ENCRYPTION_KEYS: '' },
    { PII_ENCRYPTION_KEYS: 'v1:not-base64' },
    { PII_ENCRYPTION_KEYS: 'v1:YWJj' },
    { PII_ENCRYPTION_KEYS: `1:${encryptionKey}` },
  ]
  for (const override of cases) {
    const errors = validateReleaseEnvironment(validEnv(override))
    assert.ok(errors.length > 0, JSON.stringify(override))
    assert.ok(errors.every((error) => !error.includes(secret) && !error.includes(indexKey) && !error.includes(encryptionKey)))
  }
})

test('psql receives a parsed database URL through PG environment variables', (t) => {
  const tools = fakeTools(t, { requirePGEnv: true })
  const result = run(['check'], validEnv(), tools)
  assert.equal(result.status, 0, result.stderr)
  const calls = readFileSync(tools.log, 'utf8')
  assert.ok(!calls.includes(secret))
})

test('release environment requires positive production withdrawal limits', () => {
  for (const key of ['COMPLIANCE_MAX_PER_TX_MINOR', 'COMPLIANCE_MAX_DAILY_MINOR']) {
    for (const value of ['', '0', '-1', '1.5', '9223372036854775808']) {
      const errors = validateReleaseEnvironment(validEnv({ [key]: value }))
      assert.ok(errors.some((error) => error.includes(key)), `${key}=${value}: ${errors}`)
    }
  }
})

test('dry-run prints the safe release order and executes no migration or cluster command', (t) => {
  const tools = fakeTools(t)
  const result = run(['migrate', '--dry-run'], validEnv(), tools)
  assert.equal(result.status, 0, result.stderr)
  assert.match(result.stdout, /1[\s\S]*006_kyc_index_hmac[\s\S]*2[\s\S]*kyc-index-migrate[\s\S]*3[\s\S]*new code/i)
  assert.equal(existsSync(tools.log), false)
  assert.ok(!result.stdout.includes(secret))
  assert.ok(!result.stdout.includes(indexKey))
  assert.ok(!result.stdout.includes(encryptionKey))
})

test('migration applies 006 and verifies it before applying the bounded Job', (t) => {
  const tools = fakeTools(t, { applied: 'f' })
  const result = run(['migrate'], validEnv(), tools)
  assert.equal(result.status, 0, result.stderr)
  const calls = readFileSync(tools.log, 'utf8').trim().split('\n')
  const sql = calls.findIndex((call) => call.startsWith('psql ') && call.includes(' -f '))
  const verify = calls.findIndex((call, index) => index > sql && call.startsWith('psql ') && call.includes(' -c '))
  const apply = calls.findIndex((call) => call.startsWith('kubectl ') && call.includes(' apply '))
  assert.ok(sql >= 0 && verify > sql && apply > verify, calls.join('\n'))
  assert.ok(calls.some((call) => call.startsWith('kubectl ') && call.includes(' wait ')))
  assert.ok(calls.every((call) => !call.includes(secret) && !call.includes(indexKey) && !call.includes(encryptionKey)))
  assert.ok(!result.stdout.includes(secret))
  assert.ok(!result.stderr.includes(secret))
})

test('preflight fails closed when migration 006 is absent', (t) => {
  const tools = fakeTools(t, { applied: 'f' })
  const result = run(['check'], validEnv(), tools)
  assert.equal(result.status, 1)
  assert.match(result.stderr, /006_kyc_index_hmac|migration/i)
  assert.ok(!result.stderr.includes(secret))
})

test('migration command failure stops before the Job and returns nonzero without secrets', (t) => {
  const tools = fakeTools(t, { applied: 'f', fail: 'psql' })
  const result = run(['migrate'], validEnv(), tools)
  assert.equal(result.status, 1)
  const calls = readFileSync(tools.log, 'utf8')
  assert.doesNotMatch(calls, /kubectl/)
  assert.ok(!result.stdout.includes(secret))
  assert.ok(!result.stderr.includes(secret))
})

test('invalid usage and invalid environment fail nonzero', (t) => {
  const tools = fakeTools(t)
  assert.equal(run([], validEnv(), tools).status, 2)
  const invalid = run(['check'], validEnv({ KYC_INDEX_KEY: secret }), tools)
  assert.equal(invalid.status, 1)
  assert.match(invalid.stderr, /KYC_INDEX_KEY/)
  assert.ok(!invalid.stderr.includes(secret))
})
