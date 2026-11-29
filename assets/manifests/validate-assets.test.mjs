import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { execFile } from 'node:child_process'
import { mkdtemp, mkdir, readFile, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import {
  safeAssetPath,
  validateSvg,
  validateCatalogAsset,
  validateCatalog,
} from './validate-assets.mjs'

const execFileAsync = promisify(execFile)
const validatorPath = fileURLToPath(new URL('./validate-assets.mjs', import.meta.url))
const validSvg = '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="16" viewBox="0 0 32 16"><defs><linearGradient id="paint"/></defs><rect width="32" height="16" fill="url(#paint)"/><use href="#shape"/></svg>'

async function fixture(t, options = {}) {
  const rootDir = await mkdtemp(path.join(tmpdir(), 'catalog-validator-'))
  t.after(() => rm(rootDir, { recursive: true, force: true }))
  const text = options.svg ?? validSvg
  const relativePath = 'source/test.svg'
  const absolutePath = path.join(rootDir, relativePath)
  await mkdir(path.dirname(absolutePath), { recursive: true })
  await writeFile(absolutePath, text)
  const buffer = Buffer.from(text)
  const asset = {
    assetId: 'test.svg',
    relativePath,
    bytes: buffer.length,
    sha256: createHash('sha256').update(buffer).digest('hex'),
    width: 32,
    height: 16,
    maxBytes: buffer.length + 1,
  }
  return { rootDir, text, absolutePath, asset }
}

async function writeManifest(rootDir, assets, overrides = {}) {
  const manifestPath = path.join(rootDir, 'catalog.json')
  const manifest = { schemaVersion: '1.0.0', assets, ...overrides }
  await writeFile(manifestPath, JSON.stringify(manifest))
  return { manifestPath, manifestBytes: await readFile(manifestPath) }
}

test('safeAssetPath resolves a contained relative path', (t) => {
  const rootDir = path.join(tmpdir(), 'catalog-root')
  assert.equal(safeAssetPath(rootDir, 'source/test.svg'), path.join(rootDir, 'source/test.svg'))
})

test('safeAssetPath rejects absolute, empty, backslash, NUL, and escaping paths', () => {
  const rootDir = path.join(tmpdir(), 'catalog-root')
  for (const relativePath of ['/tmp/test.svg', '', '   ', 'source\\test.svg', 'source/\0test.svg', '../test.svg', 'source/../../test.svg']) {
    assert.throws(() => safeAssetPath(rootDir, relativePath), undefined, relativePath)
  }
})

test('validateSvg accepts local fragments and matching dimensions', () => {
  assert.deepEqual(validateSvg(validSvg, { width: 32, height: 16 }), [])
})

test('validateSvg rejects unquoted external href and xlink:href values', () => {
  const cases = [
    '<svg><a href=https://example.com /></svg>',
    '<svg><use xlink:href=external.svg#shape /></svg>',
  ]
  for (const svg of cases) {
    assert.ok(validateSvg(svg, {}).some((error) => error.includes('SVG href')), svg)
  }
})

test('validateSvg accepts unquoted local href and xlink:href values', () => {
  const svg = '<svg><a href=#shape /><use xlink:href=#shape /></svg>'
  assert.deepEqual(validateSvg(svg, {}), [])
})

test('validateSvg ignores dimensions in comments when checking root dimensions', () => {
  const asset = { width: 32, height: 16 }
  const misleadingComment = '<!-- <svg viewBox="0 0 32 16" width="32" height="16"/> -->'
  const errors = validateSvg(`${misleadingComment}<svg width="64" height="32"/>`, asset)
  assert.ok(errors.some((error) => error.includes('SVG width mismatch')))
  assert.ok(errors.some((error) => error.includes('SVG height mismatch')))
  assert.deepEqual(validateSvg('<svg width="32" height="16"/><!-- <svg viewBox="0 0 64 32"/> -->', asset), [])
})

test('validateSvg ignores child element dimensions when checking root dimensions', () => {
  const asset = { width: 32, height: 16 }
  const errors = validateSvg('<svg><g width="32" height="16"><rect width="64" height="64"/></g></svg>', asset)
  assert.ok(errors.some((error) => error.includes('SVG width mismatch: unknown')))
  assert.ok(errors.some((error) => error.includes('SVG height mismatch: unknown')))
  assert.deepEqual(validateSvg('<svg width="32" height="16"><rect width="64" height="64"/></svg>', asset), [])
})

test('validateSvg rejects active SVG content', () => {
  const cases = [
    '<!DOCTYPE svg><svg/>',
    '<!ENTITY x "y"><svg/>',
    '<?xml-stylesheet href="style.css"?><svg/>',
    '<svg><script>alert(1)</script></svg>',
    '<svg><foreignObject/></svg>',
    '<svg><iframe/></svg>',
    '<svg><object/></svg>',
    '<svg><embed/></svg>',
    '<svg onload="alert(1)"/>',
    '<svg><a href="javascript:alert(1)"/></svg>',
    '<svg><a href="vbscript:alert(1)"/></svg>',
    '<svg><a href="data:text/html,test"/></svg>',
    '<svg><image href="data:image/svg+xml,test"/></svg>',
    '<svg><style>@import "external.css";</style></svg>',
    '<svg><style>rect { width: expression(alert(1)); }</style></svg>',
    '<svg><rect fill="url(external.svg#paint)"/></svg>',
    '<svg><a href="https://example.com"/></svg>',
    '<svg><use xlink:href="external.svg#shape"/></svg>',
  ]
  for (const svg of cases) {
    assert.ok(validateSvg(svg, {}).length > 0, svg)
  }
})

test('validateSvg compares viewBox or width/height with catalog dimensions', () => {
  assert.ok(validateSvg('<svg viewBox="0 0 64 32"/>', { width: 64, height: 32 }).length === 0)
  assert.ok(validateSvg('<svg width="64px" height="32px"/>', { width: 64, height: 32 }).length === 0)
  assert.ok(validateSvg('<svg viewBox="0 0 64 32"/>', { width: 32, height: 16 }).some((error) => error.includes('width')))
  assert.ok(validateSvg('<svg width="64px" height="32px"/>', { width: 64, height: 16 }).some((error) => error.includes('height')))
  assert.ok(validateSvg('<svg/>', { width: 32 }).some((error) => error.includes('width')))
})

test('validateCatalogAsset accepts a valid SVG with matching metadata', async (t) => {
  const { rootDir, asset } = await fixture(t)
  assert.deepEqual(await validateCatalogAsset(rootDir, asset), [])
})

test('validateCatalogAsset rejects path traversal before reading files', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const errors = await validateCatalogAsset(rootDir, { ...asset, relativePath: '../outside.svg' })
  assert.ok(errors.some((error) => error.includes('path')))
})

test('validateCatalogAsset rejects a symlink escaping the root despite matching size and hash', async (t) => {
  const { rootDir, absolutePath, asset, text } = await fixture(t)
  const outsideDir = await mkdtemp(path.join(tmpdir(), 'catalog-validator-outside-'))
  t.after(() => rm(outsideDir, { recursive: true, force: true }))
  const outsidePath = path.join(outsideDir, 'outside.svg')
  await writeFile(outsidePath, text)
  await rm(absolutePath)
  await symlink(outsidePath, absolutePath)

  const errors = await validateCatalogAsset(rootDir, asset)
  assert.ok(errors.some((error) => error.includes('escapes root')), errors.join('\n'))
})

test('validateCatalogAsset rejects SVG safety violations behind an in-root extensionless symlink', async (t) => {
  const svg = '<svg width="32" height="16" onload="alert(1)"/>'
  const { rootDir, absolutePath, asset, text } = await fixture(t, { svg })
  const targetPath = path.join(rootDir, 'source/payload')
  await writeFile(targetPath, text)
  await rm(absolutePath)
  await symlink(targetPath, absolutePath)

  const errors = await validateCatalogAsset(rootDir, asset)
  assert.ok(errors.some((error) => error.includes('event handler')), errors.join('\n'))
  assert.ok(!errors.some((error) => error.includes('sha256 mismatch')), errors.join('\n'))
  assert.ok(!errors.some((error) => error.includes('escapes root')), errors.join('\n'))
})

test('validateCatalogAsset requires a lowercase 64-character SHA-256', async (t) => {
  const { rootDir, asset } = await fixture(t)
  for (const sha256 of [undefined, '', 'abc', 'A'.repeat(64), 'g'.repeat(64)]) {
    const errors = await validateCatalogAsset(rootDir, { ...asset, sha256 })
    assert.ok(errors.some((error) => error.includes('sha256')), String(sha256))
  }
})

test('validateCatalogAsset preserves the existing sha256 mismatch error', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const errors = await validateCatalogAsset(rootDir, { ...asset, sha256: '0'.repeat(64) })
  assert.ok(errors.includes('sha256 mismatch'))
})

test('validateCatalogAsset preserves inherited maxBytes errors', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const errors = await validateCatalogAsset(rootDir, { ...asset, maxBytes: 1 })
  assert.ok(errors.some((error) => error.includes('byte budget exceeded')))
})

test('validateCatalogAsset compares actual bytes to catalog bytes', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const errors = await validateCatalogAsset(rootDir, { ...asset, bytes: asset.bytes + 1 })
  assert.ok(errors.some((error) => error.includes('byte size mismatch')))
})

test('validateCatalogAsset reports SVG safety violations', async (t) => {
  const svg = '<svg width="32" height="16" onload="alert(1)"/>'
  const { rootDir, asset } = await fixture(t, { svg })
  const errors = await validateCatalogAsset(rootDir, asset)
  assert.ok(errors.some((error) => error.includes('event handler')))
})

test('validateCatalog validates every asset without mutating the manifest', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const { manifestPath, manifestBytes } = await writeManifest(rootDir, [asset, { ...asset, assetId: 'bad.svg', sha256: undefined }])
  const report = await validateCatalog(rootDir, manifestPath)
  assert.equal(report.passed, 1)
  assert.equal(report.failed, 1)
  assert.equal(report.errors.length, 1)
  assert.equal(report.errors[0].assetId, 'bad.svg')
  assert.ok(Number.isFinite(Date.parse(report.generatedAt)))
  assert.deepEqual(await readFile(manifestPath), manifestBytes)
})

test('validateCatalog rejects invalid schema versions and assets collections', async (t) => {
  const { rootDir } = await fixture(t)
  for (const overrides of [{ schemaVersion: '2.0.0' }, { assets: {} }]) {
    const { manifestPath } = await writeManifest(rootDir, [], overrides)
    await assert.rejects(validateCatalog(rootDir, manifestPath), /schemaVersion|assets/)
  }
})

test('CLI prints JSON and leaves the manifest unchanged when no report is requested', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const { manifestPath, manifestBytes } = await writeManifest(rootDir, [asset])
  const { stdout, stderr } = await execFileAsync(process.execPath, [validatorPath, '--root', rootDir, '--manifest', manifestPath])
  const report = JSON.parse(stdout)
  assert.equal(report.passed, 1)
  assert.equal(report.failed, 0)
  assert.equal(stderr, '')
  assert.deepEqual(await readFile(manifestPath), manifestBytes)
})

test('CLI report mode prints only counts, writes JSON, and exits 1 for failures', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const { manifestPath, manifestBytes } = await writeManifest(rootDir, [{ ...asset, bytes: 0 }])
  const reportPath = path.join(rootDir, 'reports/nested/validation.json')
  await assert.rejects(execFileAsync(process.execPath, [validatorPath, '--root', rootDir, '--manifest', manifestPath, '--report', reportPath]), (error) => {
    assert.equal(error.code, 1)
    assert.equal(error.stdout.trim(), 'passed=0 failed=1')
    return true
  })
  const report = JSON.parse(await readFile(reportPath, 'utf8'))
  assert.equal(report.failed, 1)
  assert.deepEqual(await readFile(manifestPath), manifestBytes)
})

test('CLI refuses to overwrite the manifest when report path equals manifest', async (t) => {
  const { rootDir, asset } = await fixture(t)
  const { manifestPath, manifestBytes } = await writeManifest(rootDir, [asset])
  await assert.rejects(execFileAsync(process.execPath, [validatorPath, '--root', rootDir, '--manifest', manifestPath, '--report', manifestPath]), (error) => {
    assert.equal(error.code, 2)
    assert.match(error.stderr, /must not overwrite manifest/)
    return true
  })
  assert.deepEqual(await readFile(manifestPath), manifestBytes)
})

test('CLI exits 2 for argument errors', async () => {
  for (const args of [['--root'], ['--unknown']]) {
    await assert.rejects(execFileAsync(process.execPath, [validatorPath, ...args]), (error) => {
      assert.equal(error.code, 2)
      return true
    })
  }
})
