import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, mkdir, writeFile, readFile, rm, access } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import { buildTerminalBundles } from './build-terminal-bundles.mjs'

const v2Root = fileURLToPath(new URL('..', import.meta.url))
const IMAGE_TYPES = ['cover', 'hero', 'icon', 'poster', 'background', 'sprite', 'result']

async function writeCatalog(root, assets) {
  await mkdir(path.join(root, 'manifests'), { recursive: true })
  await writeFile(
    path.join(root, 'manifests/catalog.json'),
    JSON.stringify({ schemaVersion: '2.0.0', assets }),
  )
}

async function writeGameMasters(root, assets, generatedAt = '2026-11-30T00:00:00.000Z') {
  await mkdir(path.join(root, 'manifests'), { recursive: true })
  await writeFile(
    path.join(root, 'manifests/game-masters.json'),
    JSON.stringify({ schemaVersion: '2.0.0', generatedAt, assets }),
  )
}

async function writeMaster(root, relativePath, width, height) {
  const file = path.join(root, relativePath)
  await mkdir(path.dirname(file), { recursive: true })
  await sharp({ create: { width, height, channels: 4, background: '#112233' } }).png().toFile(file)
  return file
}

test('builds distinct h5 and web cover sizes from one master', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeCatalog(root, [
    { assetId: 'canada28-cover', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png' },
  ])

  const result = await buildTerminalBundles(root, { h5: { cover: [640, 360] }, web: { cover: [960, 540] } })

  assert.equal(result.files.length, 2)
  const h5Meta = await sharp(path.join(root, 'terminals/h5/canada28/cover.png')).metadata()
  const webMeta = await sharp(path.join(root, 'terminals/web/canada28/cover.png')).metadata()
  assert.deepEqual([h5Meta.width, h5Meta.height], [640, 360])
  assert.deepEqual([webMeta.width, webMeta.height], [960, 540])

  const manifest = JSON.parse(await readFile(path.join(root, 'terminals/manifest.json'), 'utf8'))
  assert.equal(manifest.schemaVersion, '2.0.0')
  assert.deepEqual(manifest.files, result.files)
})

test('copies audio and model masters unchanged for every terminal', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const audioPath = path.join(root, 'games/canada28/masters/bgm.mp3')
  const modelPath = path.join(root, 'games/canada28/masters/table.glb')
  await mkdir(path.dirname(audioPath), { recursive: true })
  await writeFile(audioPath, Buffer.from('audio-bytes'))
  await writeFile(modelPath, Buffer.from('model-bytes'))
  await writeCatalog(root, [
    { assetId: 'canada28-bgm', gameId: 'canada28', terminal: 'master', assetType: 'audio', relativePath: 'games/canada28/masters/bgm.mp3' },
    { assetId: 'canada28-table', gameId: 'canada28', terminal: 'master', assetType: 'model', relativePath: 'games/canada28/masters/table.glb' },
  ])

  const result = await buildTerminalBundles(root, {
    h5: { assetTypes: ['audio', 'model'] },
    web: { assetTypes: ['audio', 'model'] },
  })

  assert.equal(result.files.length, 4)
  assert.equal(await readFile(path.join(root, 'terminals/h5/canada28/bgm.mp3'), 'utf8'), 'audio-bytes')
  assert.equal(await readFile(path.join(root, 'terminals/web/canada28/table.glb'), 'utf8'), 'model-bytes')
})

test('accepts the terminals array shape used by terminal-map.json', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeCatalog(root, [
    { assetId: 'canada28-cover', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png' },
  ])

  const result = await buildTerminalBundles(root, {
    schemaVersion: '2.0.0',
    terminals: [{ terminal: 'h5', imageRoot: 'out/h5/images', assetTypes: ['cover'], cover: [320, 180] }],
  })

  assert.equal(result.files.length, 1)
  const meta = await sharp(path.join(root, 'terminals/h5/canada28/cover.png')).metadata()
  assert.deepEqual([meta.width, meta.height], [320, 180])
})

test('rejects legacy terminal output paths', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await assert.rejects(() => buildTerminalBundles(root, { h5: { output: '../frontend-assets' } }), /legacy/)
})

test('rejects legacy resource and image roots', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await assert.rejects(
    () => buildTerminalBundles(root, { terminals: [{ terminal: 'web', resourceRoot: 'frontend-assets/v2' }] }),
    /legacy/i,
  )
  await assert.rejects(
    () => buildTerminalBundles(root, { terminals: [{ terminal: 'web', imageRoot: 'apps/frontend-assets/images' }] }),
    /legacy/i,
  )
})

test('rejects terminal ids and gameIds that escape the bundle root', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 64, 64)
  await writeCatalog(root, [
    { assetId: 'escape-cover', gameId: '../../escape', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png' },
  ])

  await assert.rejects(
    () => buildTerminalBundles(root, { '..': { cover: [32, 32] } }),
    /unsafe terminal/,
  )
  await assert.rejects(
    () => buildTerminalBundles(root, { h5: { cover: [32, 32] } }),
    /unsafe gameId/,
  )
  await assert.rejects(access(path.join(root, 'terminals', 'escape')), /ENOENT/)
  await assert.rejects(access(path.join(path.dirname(root), 'escape')), /ENOENT/)
})

test('throws when a selected assetType has no size and no default', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeCatalog(root, [
    { assetId: 'canada28-cover', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png' },
    { assetId: 'canada28-hero', gameId: 'canada28', terminal: 'master', assetType: 'hero', relativePath: 'games/canada28/masters/cover.png' },
  ])

  await assert.rejects(
    () => buildTerminalBundles(root, { h5: { assetTypes: ['cover', 'hero'], cover: [320, 180] } }),
    /h5.*hero|hero.*h5/,
  )
})

test('fails an empty build unless allowEmpty is set', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'shared/cards/A.png', 64, 64)
  await writeCatalog(root, [
    { assetId: 'shared-a', gameId: 'shared', terminal: 'master', assetType: 'playing-card', relativePath: 'shared/cards/A.png' },
  ])
  const config = { h5: { assetTypes: ['cover'], cover: [320, 180] } }

  await assert.rejects(() => buildTerminalBundles(root, config), /no master assets/)
  const result = await buildTerminalBundles(root, config, { allowEmpty: true })
  assert.deepEqual(result.files, [])
  assert.deepEqual(result.warnings, [])
})

test('rejects legacy audio and model roots and ignores non-string values', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeCatalog(root, [])
  await assert.rejects(
    () => buildTerminalBundles(root, { terminals: [{ terminal: 'web', audioRoot: '../frontend-assets/audio' }] }),
    /legacy/i,
  )
  await assert.rejects(
    () => buildTerminalBundles(root, { terminals: [{ terminal: 'web', modelRoot: '../frontend-assets/models' }] }),
    /legacy/i,
  )
  const result = await buildTerminalBundles(
    root,
    { h5: { output: ['not-a-string'], audioRoot: null, modelRoot: 42 } },
    { allowEmpty: true },
  )
  assert.deepEqual(result.files, [])
})

test('throws on non-object terminal rules instead of dropping them', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await assert.rejects(
    () => buildTerminalBundles(root, { h5: { cover: [10, 10] }, web: 'frontend-assets' }),
    /must be an object/,
  )
})

test('throws on duplicate masters for the same game and asset type', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover-a.png', 64, 64)
  await writeMaster(root, 'games/canada28/masters/cover-b.png', 64, 64)
  await writeCatalog(root, [
    { assetId: 'canada28-cover-a', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover-a.png' },
    { assetId: 'canada28-cover-b', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover-b.png' },
  ])

  await assert.rejects(
    () => buildTerminalBundles(root, { h5: { cover: [32, 32] } }),
    /duplicate/,
  )
})

test('writes root-relative POSIX paths into the manifest', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeCatalog(root, [
    { assetId: 'canada28-cover', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png' },
  ])

  const result = await buildTerminalBundles(root, { h5: { cover: [640, 360] } })
  const manifest = JSON.parse(await readFile(path.join(root, 'terminals/manifest.json'), 'utf8'))

  assert.deepEqual(manifest.files, ['terminals/h5/canada28/cover.png'])
  assert.deepEqual(result.files, manifest.files)
  for (const file of manifest.files) {
    assert.ok(!path.isAbsolute(file), `${file} must be relative`)
    assert.ok(!file.includes('\\'), `${file} must use POSIX separators`)
  }
})

test('reports warnings when the target exceeds the master dimensions', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/hero.png', 100, 100)
  await writeCatalog(root, [
    { assetId: 'canada28-hero', gameId: 'canada28', terminal: 'master', assetType: 'hero', relativePath: 'games/canada28/masters/hero.png' },
  ])

  const upscaled = await buildTerminalBundles(root, { h5: { hero: [200, 120] } })
  assert.equal(upscaled.files.length, 1)
  assert.equal(upscaled.warnings.length, 1)
  assert.match(upscaled.warnings[0], /upscal/i)
  assert.match(upscaled.warnings[0], /h5/)
  assert.match(upscaled.warnings[0], /hero/)
  const meta = await sharp(path.join(root, 'terminals/h5/canada28/hero.png')).metadata()
  assert.deepEqual([meta.width, meta.height], [200, 120])

  const downscaled = await buildTerminalBundles(root, { h5: { hero: [50, 25] } })
  assert.deepEqual(downscaled.warnings, [])
})

test('merges catalog.json with game-masters.json and skips shared asset types', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeMaster(root, 'shared/cards/A.png', 64, 64)
  await writeCatalog(root, [
    { assetId: 'shared-a', gameId: 'shared', terminal: 'master', assetType: 'playing-card', relativePath: 'shared/cards/A.png' },
  ])
  await writeGameMasters(root, [
    { assetId: 'canada28-cover-master', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png', width: 1920, height: 1080 },
  ])

  const result = await buildTerminalBundles(root, { h5: { cover: [640, 360] } })

  assert.deepEqual(result.files, ['terminals/h5/canada28/cover.png'])
  await assert.rejects(access(path.join(root, 'terminals/h5/shared/playing-card.png')), /ENOENT/)
})

test('writes terminals/catalog.json entries with real bytes and sha256', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 1920, 1080)
  await writeCatalog(root, [])
  await writeGameMasters(root, [
    { assetId: 'canada28-cover-master', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png', width: 1920, height: 1080 },
  ])

  const result = await buildTerminalBundles(root, { h5: { cover: [640, 360] }, web: { cover: [960, 540] } })
  const catalog = JSON.parse(await readFile(path.join(root, 'terminals/catalog.json'), 'utf8'))

  assert.equal(catalog.schemaVersion, '2.0.0')
  assert.equal(typeof catalog.generatedAt, 'string')
  assert.ok(Array.isArray(catalog.assets))
  assert.equal(catalog.assets.length, result.files.length)
  const ids = catalog.assets.map(entry => entry.assetId)
  assert.deepEqual(ids, [...ids].sort())
  assert.deepEqual(ids, ['canada28-cover-h5', 'canada28-cover-web'])

  for (const entry of catalog.assets) {
    assert.equal(entry.gameId, 'canada28')
    assert.equal(entry.assetType, 'cover')
    assert.ok(['h5', 'web'].includes(entry.terminal))
    assert.equal(entry.relativePath, `terminals/${entry.terminal}/canada28/cover.png`)
    assert.equal(entry.sourceType, 'synthesized')
    assert.equal(entry.licenseReference, 'original-generated-assets')
    assert.equal(entry.validationStatus, 'passed')
    const [width, height] = entry.terminal === 'h5' ? [640, 360] : [960, 540]
    assert.deepEqual([entry.width, entry.height], [width, height])
    const file = path.join(root, entry.relativePath)
    const buffer = await readFile(file)
    const metadata = await sharp(buffer).metadata()
    assert.deepEqual([metadata.width, metadata.height], [width, height])
    assert.equal(entry.bytes, buffer.length)
    assert.equal(entry.sha256, createHash('sha256').update(buffer).digest('hex'))
  }

  const final = JSON.parse(await readFile(path.join(root, 'manifests/catalog-final.json'), 'utf8'))
  assert.equal(final.schemaVersion, '2.0.0')
  assert.equal(typeof final.generatedAt, 'string')
  assert.deepEqual(final.assets.filter(entry => entry.terminal !== 'master'), catalog.assets)
  assert.deepEqual(final.assets.map(entry => entry.assetId), [
    'canada28-cover-h5',
    'canada28-cover-master',
    'canada28-cover-web',
  ])
})

test('catalog-final.json excludes shared assets and covers every final game', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const games = [
    'speed-baccarat', 'classic-baccarat', 'lucky-baccarat', 'dragon-tiger', 'dice.sicbo',
    'canada28', 'aviator', 'lucky-racing', 'fruit-machine', 'mahjong',
  ]
  const masters = []
  const duplicated = []
  for (const gameId of games) {
    const relativePath = `games/${gameId}/masters/cover.png`
    await writeMaster(root, relativePath, 32, 32)
    masters.push({ assetId: `${gameId}-cover-master`, gameId, terminal: 'master', assetType: 'cover', relativePath, width: 32, height: 32 })
    if (gameId === 'canada28') {
      // Same assetId in both catalogs must be deduped, not derived twice.
      duplicated.push({ assetId: 'canada28-cover-master', gameId, terminal: 'master', assetType: 'cover', relativePath })
    }
  }
  await writeMaster(root, 'shared/cards/A.png', 16, 16)
  await writeCatalog(root, [
    { assetId: 'shared-a', gameId: 'shared', terminal: 'master', assetType: 'playing-card', relativePath: 'shared/cards/A.png' },
    ...duplicated,
  ])
  await writeGameMasters(root, masters)

  const result = await buildTerminalBundles(root, { h5: { assetTypes: ['cover'], cover: [8, 8] } })
  assert.equal(result.files.length, games.length)

  const final = JSON.parse(await readFile(path.join(root, 'manifests/catalog-final.json'), 'utf8'))
  assert.equal(final.schemaVersion, '2.0.0')
  assert.equal(final.generatedAt, '2026-11-30T00:00:00.000Z')
  assert.equal(final.assets.length, games.length * 2)
  assert.ok(!final.assets.some(asset => asset.gameId === 'shared' || asset.assetId === 'shared-a'))
  for (const gameId of games) {
    assert.ok(final.assets.some(asset => asset.gameId === gameId && asset.terminal === 'master'), `${gameId} master missing`)
    assert.ok(final.assets.some(asset => asset.gameId === gameId && asset.terminal === 'h5'), `${gameId} h5 missing`)
  }
  const ids = final.assets.map(asset => asset.assetId)
  assert.deepEqual(ids, [...ids].sort())
  for (const asset of final.assets) {
    assert.ok(!path.isAbsolute(asset.relativePath))
    assert.ok(!asset.relativePath.includes('\\'))
    await access(path.join(root, asset.relativePath))
  }
})

test('accepts options.catalogPaths to override the catalog inputs', async t => {
  const root = await mkdtemp(path.join(tmpdir(), 'v2-terminal-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  await writeMaster(root, 'games/canada28/masters/cover.png', 32, 32)
  await mkdir(path.join(root, 'manifests'), { recursive: true })
  await writeFile(
    path.join(root, 'manifests/custom-masters.json'),
    JSON.stringify({
      schemaVersion: '2.0.0',
      generatedAt: '2026-11-30T00:00:00.000Z',
      assets: [
        { assetId: 'canada28-cover-master', gameId: 'canada28', terminal: 'master', assetType: 'cover', relativePath: 'games/canada28/masters/cover.png', width: 32, height: 32 },
      ],
    }),
  )

  const result = await buildTerminalBundles(
    root,
    { h5: { cover: [8, 8] } },
    { catalogPaths: ['manifests/custom-masters.json'] },
  )

  assert.deepEqual(result.files, ['terminals/h5/canada28/cover.png'])
  const final = JSON.parse(await readFile(path.join(root, 'manifests/catalog-final.json'), 'utf8'))
  assert.deepEqual(final.assets.map(asset => asset.assetId), ['canada28-cover-h5', 'canada28-cover-master'])
})

test('terminal-map.json declares the five terminals with every image type', async () => {
  const map = JSON.parse(await readFile(path.join(v2Root, 'manifests/terminal-map.json'), 'utf8'))

  assert.equal(map.schemaVersion, '2.0.0')
  assert.deepEqual(
    map.terminals.map(entry => entry.terminal),
    ['h5', 'web', 'android', 'ios', 'harmony'],
  )
  for (const terminal of map.terminals) {
    for (const key of ['resourceRoot', 'imageRoot', 'audioRoot', 'modelRoot']) {
      assert.equal(typeof terminal[key], 'string', `${terminal.terminal} is missing ${key}`)
      assert.ok(!terminal[key].includes('frontend-assets'), `${terminal.terminal} ${key} must not use legacy paths`)
    }
    assert.deepEqual(
      [...terminal.assetTypes].sort(),
      [...IMAGE_TYPES].sort(),
      `${terminal.terminal} assetTypes must cover ${IMAGE_TYPES.join('/')}`,
    )
    for (const type of IMAGE_TYPES) {
      assert.ok(Array.isArray(terminal[type]) && terminal[type].length === 2, `${terminal.terminal} is missing ${type} size`)
    }
  }
})
