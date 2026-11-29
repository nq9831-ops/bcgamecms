import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { join } from 'node:path'
import { test } from 'node:test'
import { REPO_ROOT, createNativeFixture, readMatrix, writeMatrix } from './test-fixtures.mjs'

const AUDITOR = join(REPO_ROOT, 'scripts/fullend/audit-fullend.mjs')
const REQUIRED_COVERAGE = [
  'android',
  'domestic-flagship',
  'domestic-midrange',
  'domestic-entry-level',
  'domestic-foldable',
  'foldable-folded',
  'foldable-unfolded',
  'iphone-small-screen',
  'iphone-pro-max',
  'harmonyos-phone',
  'harmonyos-tablet',
  'desktop-web',
  'desktop-h5',
]

async function validate(matrix) {
  const { validateDeviceMatrix } = await import('./audit-fullend.mjs')
  return validateDeviceMatrix(matrix)
}

async function audit(root) {
  const { auditFullend } = await import('./audit-fullend.mjs')
  return auditFullend({ root })
}

test('ships every domestic-first, iPhone, HarmonyOS, desktop Web, and H5 viewport class', async () => {
  const matrix = await readMatrix()
  assert.equal(matrix.schemaVersion, 1)
  assert.equal(matrix.policy.market, 'domestic-first')
  assert.equal(matrix.policy.nativeOnly, true)
  assert.equal(matrix.policy.desktopWeb, true)
  assert.equal(matrix.policy.h5, true)
  assert.equal(matrix.profiles.length, 12)

  const coverage = [...new Set(matrix.profiles.flatMap((profile) => profile.coverage))].sort()
  assert.deepEqual(coverage, [...REQUIRED_COVERAGE].sort())
  assert.deepEqual(await validate(matrix), [])

  const foldable = matrix.profiles.filter((profile) => profile.coverage.includes('domestic-foldable'))
  assert.equal(foldable.length, 2)
  assert.ok(foldable.some((profile) => profile.coverage.includes('foldable-folded')))
  assert.ok(foldable.some((profile) => profile.coverage.includes('foldable-unfolded')))
})

test('accepts a valid matrix fixture', async () => {
  assert.deepEqual(await validate(await readMatrix()), [])
})

test('rejects duplicate profile identifiers', async () => {
  const matrix = await readMatrix()
  matrix.profiles[1].id = matrix.profiles[0].id
  const errors = await validate(matrix)
  assert.equal(errors[0]?.code, 'device-matrix.duplicate-id')
})

test('rejects a zero-sized viewport', async () => {
  const matrix = await readMatrix()
  matrix.profiles[0].viewport.width = 0
  assert.ok((await validate(matrix)).some((error) => error.code === 'device-matrix.invalid-viewport'))
})

test('rejects a non-positive device scale factor', async () => {
  const matrix = await readMatrix()
  matrix.profiles[0].deviceScaleFactor = 0
  assert.ok((await validate(matrix)).some((error) => error.code === 'device-matrix.invalid-scale'))
})

test('rejects a matrix that loses the folded or unfolded class', async () => {
  const matrix = await readMatrix()
  matrix.profiles = matrix.profiles.filter((profile) => !profile.coverage.includes('domestic-foldable'))
  const errors = await validate(matrix)
  assert.ok(errors.some((error) => error.code === 'device-matrix.missing-coverage' && error.coverage === 'foldable-folded'))
  assert.ok(errors.some((error) => error.code === 'device-matrix.missing-coverage' && error.coverage === 'foldable-unfolded'))
})

test('rejects a matrix without desktop H5 coverage', async () => {
  const matrix = await readMatrix()
  matrix.profiles = matrix.profiles.filter((profile) => !profile.coverage.includes('desktop-h5'))
  assert.ok((await validate(matrix)).some((error) => error.code === 'device-matrix.missing-coverage' && error.coverage === 'desktop-h5'))
})

test('rejects coverage labels attached to the wrong platform', async () => {
  const matrix = await readMatrix()
  matrix.profiles = matrix.profiles.filter((profile) => !profile.coverage.includes('desktop-h5'))
  matrix.profiles.find((profile) => profile.id === 'web-desktop-large').coverage.push('desktop-h5')
  const errors = await validate(matrix)
  assert.ok(errors.some((error) => error.code === 'device-matrix.coverage-platform'))
  assert.ok(errors.some((error) => error.code === 'device-matrix.missing-coverage' && error.coverage === 'desktop-h5'))
})

test('rejects one foldable profile claiming both folded and unfolded states', async () => {
  const matrix = await readMatrix()
  matrix.profiles = matrix.profiles.filter((profile) => !profile.coverage.includes('foldable-folded'))
  matrix.profiles.find((profile) => profile.coverage.includes('foldable-unfolded')).coverage.push('foldable-folded')
  const errors = await validate(matrix)
  assert.ok(errors.some((error) => error.code === 'device-matrix.foldable-state'))
})

test('rejects an unsupported matrix schema', async () => {
  const matrix = await readMatrix()
  matrix.schemaVersion = 2
  assert.ok((await validate(matrix)).some((error) => error.code === 'device-matrix.schema'))
})

test('audits a complete repository fixture successfully', async (t) => {
  const root = await createNativeFixture(t)
  await writeMatrix(root, await readMatrix())
  const result = await audit(root)
  assert.equal(result.ok, true)
  assert.deepEqual(result.errors, [])
  assert.equal(result.deviceMatrix.ok, true)
  assert.equal(result.deviceMatrix.profileCount, 12)
  assert.equal(result.nativeSurfaces.ok, true)
})

test('reports a missing matrix as a machine-readable audit failure', async (t) => {
  const root = await createNativeFixture(t)
  const result = await audit(root)
  assert.equal(result.ok, false)
  assert.equal(result.deviceMatrix.ok, false)
  assert.ok(result.errors.some((error) => error.code === 'device-matrix.missing'))
})

test('includes native-surface violations in the unified result', async (t) => {
  const root = await createNativeFixture(t)
  await writeMatrix(root, await readMatrix())
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nlet browser = WKWebView()\n')
  const result = await audit(root)
  assert.equal(result.ok, false)
  assert.equal(result.deviceMatrix.ok, true)
  assert.equal(result.nativeSurfaces.ok, false)
  assert.ok(result.nativeSurfaces.violations.some((item) => item.rule === 'webview'))
})

test('CLI emits JSON and distinguishes valid and invalid repositories by exit code', async (t) => {
  const root = await createNativeFixture(t)
  await writeMatrix(root, await readMatrix())
  const valid = spawnSync(process.execPath, [AUDITOR, '--root', root], { encoding: 'utf8' })
  assert.equal(valid.status, 0, valid.stderr)
  assert.equal(JSON.parse(valid.stdout).ok, true)

  const { rm } = await import('node:fs/promises')
  await rm(join(root, 'scripts/fullend/device-matrix.json'))
  const invalid = spawnSync(process.execPath, [AUDITOR, '--root', root], { encoding: 'utf8' })
  assert.equal(invalid.status, 1, invalid.stderr)
  assert.equal(JSON.parse(invalid.stdout).ok, false)
})
