import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, mkdir, writeFile, rm, readFile, cp } from 'node:fs/promises'
import { spawnSync } from 'node:child_process'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import { validateCatalog, validateGameCoverage, validateTerminalCoverage, validateNoLegacyReferences } from './validate-v2.mjs'

const games = ['speed-baccarat','classic-baccarat','lucky-baccarat','dragon-tiger','dice.sicbo','canada28','aviator','lucky-racing','fruit-machine','mahjong']
const v2Root = fileURLToPath(new URL('..', import.meta.url))
const sharedCatalogPath = path.join(v2Root, 'manifests/catalog.json')

function asset(gameId, terminal='master') {
  return { assetId: `${gameId}-${terminal}`, gameId, terminal, assetType: 'image', relativePath: `games/${gameId}/exports/icon.png`, bytes: 1, sha256: '0'.repeat(64), sourceType: 'ai-generated', licenseReference: 'original', validationStatus: 'passed' }
}

test('accepts all ten final games', () => {
  assert.deepEqual(validateGameCoverage(games.map(g => asset(g))), [])
})

test('rejects cancelled games', () => {
  const errors = validateGameCoverage([...games.map(g => asset(g)), asset('texas-holdem')])
  assert.ok(errors.some(e => e.includes('texas-holdem')))
})

test('requires five terminal packages', () => {
  const assets = games.flatMap(g => ['h5','web','android','ios','harmony'].map(t => asset(g,t)))
  assert.deepEqual(validateTerminalCoverage(assets), [])
})

test('rejects missing harmony package', () => {
  const assets = games.flatMap(g => ['h5','web','android','ios'].map(t => asset(g,t)))
  assert.ok(validateTerminalCoverage(assets).some(e => e.includes('harmony')))
})

test('rejects legacy asset paths', () => {
  const a = asset('canada28')
  a.relativePath = '../frontend-assets/assets/games/canada28/icon.png'
  assert.ok(validateNoLegacyReferences([a]).some(e => e.includes('legacy')))
})

test('rejects empty glb files', async () => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-glb-'))
  try {
    await mkdir(path.join(root,'models'), { recursive: true })
    await writeFile(path.join(root,'models/empty.glb'), '')
    const { validateGlb } = await import('./validate-v2.mjs')
    const errors = await validateGlb(root, { relativePath: 'models/empty.glb' })
    assert.ok(errors.some(e => e.includes('empty')))
  } finally {
    await rm(root, { recursive: true, force: true })
  }
})

const cliPath = fileURLToPath(new URL('./validate-v2.mjs', import.meta.url))

function runCli(args = [], cwd = tmpdir()) {
  return spawnSync(process.execPath, [cliPath, ...args], { cwd, encoding: 'utf8' })
}

async function createCatalogFixture(t, assets = []) {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-cli-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const catalog = path.join(root, 'catalog.json')
  await writeFile(catalog, JSON.stringify({ schemaVersion: '2.0.0', generatedAt: '2026-11-30T00:00:00.000Z', assets }))
  return { root, catalog }
}

async function writePng(root, relativePath, hasAlpha = true) {
  const file = path.join(root, relativePath)
  await mkdir(path.dirname(file), { recursive: true })
  await sharp({
    create: {
      width: 2,
      height: 2,
      channels: hasAlpha ? 4 : 3,
      background: hasAlpha ? { r: 255, g: 0, b: 0, alpha: 255 } : { r: 255, g: 0, b: 0 },
    },
  }).png().toFile(file)
}

function sharedAsset(relativePath, variant = 'transparent') {
  return {
    ...asset('shared'),
    assetId: `shared-${path.basename(relativePath, '.png')}`,
    assetType: 'image',
    relativePath,
    variant,
  }
}

async function sharedAssets() {
  return JSON.parse(await readFile(sharedCatalogPath, 'utf8')).assets
}

async function sharedFixture(t, assets) {
  const { root, catalog } = await createCatalogFixture(t)
  await writeFile(catalog, JSON.stringify({ schemaVersion: '2.0.0', generatedAt: '2026-11-30T00:00:00.000Z', assets }))
  return { root, catalog }
}

test('shared scope accepts exactly the locked 146-asset catalog', async () => {
  const result = await validateCatalog(v2Root, sharedCatalogPath, { scope: 'shared' })
  assert.deepEqual(result, { passed: 146, failed: 0, errors: [] })
})

test('CLI --scope shared skips game and terminal coverage even with --final', () => {
  const result = runCli(['--root', v2Root, '--catalog', sharedCatalogPath, '--scope', 'shared', '--final'])
  assert.equal(result.status, 0, result.stderr)
  assert.deepEqual(JSON.parse(result.stdout), { passed: 146, failed: 0, errors: [] })
})

test('shared scope rejects an empty catalog', async t => {
  const { root, catalog } = await sharedFixture(t, [])
  const result = await validateCatalog(root, catalog, { scope: 'shared' })
  assert.equal(result.passed, 0)
  assert.ok(result.failed > 0)
  assert.ok(result.errors.some(error => error.includes('146')))
})

test('legacy shared validator options cannot bypass the completeness gate', async t => {
  const { root, catalog } = await sharedFixture(t, [])
  const result = await validateCatalog(root, catalog, { requireGames: false, requireTerminals: false })
  assert.ok(result.failed > 0)
  assert.ok(result.errors.some(error => error.includes('146')))
})

test('shared scope rejects a missing expected asset', async t => {
  const assets = await sharedAssets()
  const { root, catalog } = await sharedFixture(t, assets.filter(asset => asset.relativePath !== 'shared/chips/red.png'))
  const result = await validateCatalog(root, catalog, { scope: 'shared' })
  assert.ok(result.failed > 0)
  assert.ok(result.errors.some(error => error.includes('shared/chips/red.png')))
})

test('shared scope rejects duplicate and unexpected assets', async t => {
  const assets = await sharedAssets()
  const duplicate = { ...assets[0], assetId: 'duplicate-card' }
  const { root, catalog } = await sharedFixture(t, [...assets, duplicate])
  const result = await validateCatalog(root, catalog, { scope: 'shared' })
  assert.ok(result.failed > 0)
  assert.ok(result.errors.some(error => error.includes('duplicate')))
  assert.ok(result.errors.some(error => error.includes('147')))
})

test('shared scope rejects SHA-256 and byte metadata tampering', async t => {
  const assets = await sharedAssets()
  assets.find(asset => asset.relativePath === 'shared/chips/red.png').sha256 = '0'.repeat(64)
  assets.find(asset => asset.relativePath === 'shared/dice/ivory-die.png').bytes += 1
  const { root, catalog } = await sharedFixture(t, assets)
  const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
  assert.ok(result.errors.some(error => error.includes('SHA-256')))
  assert.ok(result.errors.some(error => error.includes('byte')))
})

test('shared scope rejects changed asset bytes', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-hash-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await cp(path.join(v2Root, 'shared'), path.join(root, 'shared'), { recursive: true })
  const { catalog } = await sharedFixture(t, await sharedAssets())
  await writeFile(path.join(root, 'shared/chips/red.png'), Buffer.concat([await readFile(path.join(root, 'shared/chips/red.png')), Buffer.from([0])]))
  const result = await validateCatalog(root, catalog, { scope: 'shared' })
  assert.ok(result.errors.some(error => error.includes('shared/chips/red.png')))
  assert.ok(result.errors.some(error => error.includes('SHA-256')))
})

test('shared scope rejects wrong dimensions in catalog metadata', async t => {
  const assets = await sharedAssets()
  assets.find(asset => asset.relativePath === 'shared/cards/spades/A.png').width = 512
  const { root, catalog } = await sharedFixture(t, assets)
  const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
  assert.ok(result.errors.some(error => error.includes('dimensions')))
})

test('shared scope enforces ownership, source, license and validation metadata', async t => {
  const base = await sharedAssets()
  const mutations = [
    ['gameId', 'canada28'],
    ['terminal', 'web'],
    ['sourceType', 'manual'],
    ['licenseReference', 'unknown'],
    ['validationStatus', 'pending'],
  ]
  for (const [field, value] of mutations) {
    const assets = structuredClone(base)
    assets.find(asset => asset.relativePath === 'shared/chips/red.png')[field] = value
    const { root, catalog } = await sharedFixture(t, assets)
    const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
    assert.ok(result.errors.some(error => error.includes(field)), `${field}=${value}`)
  }
})

test('shared scope rejects duplicate asset IDs', async t => {
  const assets = await sharedAssets()
  assets[1].assetId = assets[0].assetId
  const { root, catalog } = await sharedFixture(t, assets)
  const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
  assert.ok(result.errors.some(error => error.includes('duplicate shared assetId')), result.errors.join('\n'))
})

test('shared scope rejects missing and schema-invalid asset IDs', async t => {
  const base = await sharedAssets()
  for (const mutation of ['missing', 'Invalid_ID', '']) {
    const assets = structuredClone(base)
    const target = assets.find(asset => asset.relativePath === 'shared/chips/red.png')
    if (mutation === 'missing') delete target.assetId
    else target.assetId = mutation
    const { root, catalog } = await sharedFixture(t, assets)
    const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
    assert.ok(result.errors.some(error => error.includes('assetId')), `${mutation}: ${result.errors.join('\n')}`)
  }
})

test('shared scope enforces grouped asset types and the batch0-shared recipe', async t => {
  const base = await sharedAssets()
  const mutations = [
    ['assetType', 'image'],
    ['assetType', ''],
    ['assetType', 'missing'],
    ['recipeId', 'another-recipe'],
    ['recipeId', 'missing'],
  ]
  for (const [field, value] of mutations) {
    const assets = structuredClone(base)
    const target = assets.find(asset => asset.relativePath === 'shared/chips/red.png')
    if (value === 'missing') delete target[field]
    else target[field] = value
    const { root, catalog } = await sharedFixture(t, assets)
    const result = await validateCatalog(v2Root, catalog, { scope: 'shared' })
    assert.ok(result.errors.some(error => error.includes(field)), `${field}=${value}: ${result.errors.join('\n')}`)
  }
})

test('CLI --scope shared still rejects missing alpha and legacy references', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-alpha-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await cp(path.join(v2Root, 'shared'), path.join(root, 'shared'), { recursive: true })
  const red = path.join(root, 'shared/chips/red.png')
  await writeFile(red, await sharp(red).flatten({ background: '#ffffff' }).removeAlpha().png().toBuffer())
  const assets = await sharedAssets()
  assets.push(sharedAsset('frontend-assets/assets/shared/legacy.png', 'opaque'))
  const { catalog } = await sharedFixture(t, assets)
  const result = runCli(['--root', root, '--catalog', catalog, '--scope', 'shared'])
  assert.equal(result.status, 1)
  const output = JSON.parse(result.stdout)
  assert.ok(output.errors.some(error => error.includes('transparent png has no alpha channel')))
  assert.ok(output.errors.some(error => error.includes('legacy reference: ')))
})

test('CLI --catalog validates a temporary catalog without requiring terminal coverage', async t => {
  const { root, catalog } = await createCatalogFixture(t)
  const result = runCli(['--root', root, '--catalog', catalog])
  assert.equal(result.status, 1)
  const output = JSON.parse(result.stdout)
  assert.equal(output.passed, 0)
  assert.equal(output.failed, 10)
  assert.ok(output.errors.every(error => error.startsWith('missing game: ')))
})

test('CLI --final additionally requires every game on every terminal', async t => {
  const { root, catalog } = await createCatalogFixture(t)
  const result = runCli(['--root', root, '--catalog', catalog, '--final'])
  assert.equal(result.status, 1)
  const output = JSON.parse(result.stdout)
  assert.equal(output.passed, 0)
  assert.equal(output.failed, 60)
  assert.equal(output.errors.filter(error => error.startsWith('missing terminal asset: ')).length, 50)
})
