import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { mkdtemp, readFile, rm, writeFile, cp, rename } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import { buildSharedCatalog } from './build-shared-catalog.mjs'

const v2Root = fileURLToPath(new URL('..', import.meta.url))
const generatedAt = '2026-11-30T00:00:00.000Z'

test('builds a 146-asset shared catalog with verified file metadata', async t => {
  const directory = await mkdtemp(path.join(tmpdir(), 'v2-shared-catalog-'))
  t.after(() => rm(directory, { recursive: true, force: true }))
  const catalogPath = path.join(directory, 'catalog.json')

  const catalog = await buildSharedCatalog(v2Root, catalogPath, generatedAt)

  assert.equal(catalog.schemaVersion, '2.0.0')
  assert.equal(catalog.generatedAt, generatedAt)
  assert.equal(catalog.assets.length, 146)
  assert.equal(new Set(catalog.assets.map(asset => asset.assetId)).size, 146)
  assert.deepEqual(JSON.parse(await readFile(catalogPath, 'utf8')), catalog)

  const counts = Object.fromEntries(['cards', 'chips', 'dice', 'results', 'ui/icons', 'ui/components'].map(group => [
    group,
    catalog.assets.filter(asset => asset.relativePath.startsWith(`shared/${group}/`)).length,
  ]))
  assert.deepEqual(counts, { cards: 52, chips: 6, dice: 4, results: 38, 'ui/icons': 30, 'ui/components': 16 })

  const card = catalog.assets.find(asset => asset.relativePath === 'shared/cards/spades/A.png')
  assert.ok(card)
  assert.equal(card.assetId, 'shared-cards-spades-a')
  assert.equal(card.gameId, 'shared')
  assert.equal(card.terminal, 'master')
  assert.equal(card.assetType, 'playing-card')
  assert.equal(card.sourceType, 'ai-generated')
  assert.equal(card.licenseReference, 'original-generated-assets')
  assert.equal(card.recipeId, 'batch0-shared')
  assert.equal(card.variant, 'opaque')
  assert.equal(card.validationStatus, 'passed')
  assert.equal(catalog.assets.find(asset => asset.relativePath === 'shared/chips/red.png').variant, 'transparent')

  const file = path.join(v2Root, card.relativePath)
  const buffer = await readFile(file)
  const metadata = await sharp(buffer).metadata()
  assert.equal(card.width, metadata.width)
  assert.equal(card.height, metadata.height)
  assert.equal(card.bytes, buffer.length)
  assert.equal(card.sha256, createHash('sha256').update(buffer).digest('hex'))
  assert.ok(catalog.assets.every(asset => !path.isAbsolute(asset.relativePath) && asset.relativePath.startsWith('shared/')))
})

test('rejects a same-count filename substitution before writing the catalog', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-catalog-names-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await cp(path.join(v2Root, 'shared'), path.join(root, 'shared'), { recursive: true })
  await rename(path.join(root, 'shared/chips/red.png'), path.join(root, 'shared/chips/not-red.png'))
  const catalogPath = path.join(root, 'catalog.json')
  await writeFile(catalogPath, 'existing catalog')

  await assert.rejects(buildSharedCatalog(root, catalogPath, generatedAt), /red\.png|filenames/)
  assert.equal(await readFile(catalogPath, 'utf8'), 'existing catalog')
})

test('rejects wrong asset dimensions before writing the catalog', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-catalog-dimensions-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await cp(path.join(v2Root, 'shared'), path.join(root, 'shared'), { recursive: true })
  const file = path.join(root, 'shared/chips/red.png')
  await writeFile(file, await sharp(file).resize(511, 512).png().toBuffer())
  const catalogPath = path.join(root, 'catalog.json')
  await writeFile(catalogPath, 'existing catalog')

  await assert.rejects(buildSharedCatalog(root, catalogPath, generatedAt), /dimensions|511x512/)
  assert.equal(await readFile(catalogPath, 'utf8'), 'existing catalog')
})

test('rejects an opaque playing card with Alpha before writing the catalog', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-catalog-opaque-alpha-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await cp(path.join(v2Root, 'shared'), path.join(root, 'shared'), { recursive: true })
  const file = path.join(root, 'shared/cards/spades/A.png')
  await writeFile(file, await sharp(file).ensureAlpha().png().toBuffer())
  const catalogPath = path.join(root, 'catalog.json')
  await writeFile(catalogPath, 'existing catalog')

  await assert.rejects(buildSharedCatalog(root, catalogPath, generatedAt), /opaque playing card must not have an alpha channel/)
  assert.equal(await readFile(catalogPath, 'utf8'), 'existing catalog')
})

test('rejects an incomplete shared asset library instead of publishing a partial catalog', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-shared-catalog-incomplete-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const catalogPath = path.join(root, 'catalog.json')
  await writeFile(catalogPath, 'existing catalog')

  await assert.rejects(buildSharedCatalog(root, catalogPath, generatedAt), /shared\/cards\/spades/)
  assert.equal(await readFile(catalogPath, 'utf8'), 'existing catalog')
})
