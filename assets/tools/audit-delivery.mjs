import { readFile, stat, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')
const catalog = JSON.parse(await readFile(path.join(root, 'manifests/catalog.json'), 'utf8'))
const seeds = JSON.parse(await readFile(path.join(root, 'manifests/game-seeds.json'), 'utf8'))
const expectedGames = seeds.map((seed) => seed.gameId).sort()
const checks = []
function check(name, passed, details) {
  checks.push({ name, passed: Boolean(passed), details })
}
async function exists(file) {
  try {
    return (await stat(file)).isFile()
  } catch {
    return false
  }
}
async function digest(file) {
  return createHash('sha256').update(await readFile(file)).digest('hex')
}

const assetIds = new Set(catalog.assets.map((asset) => asset.assetId))
check('unique asset ids', assetIds.size === catalog.assets.length, { total: catalog.assets.length, unique: assetIds.size })
check('all catalog records validated', catalog.assets.every((asset) => asset.validationStatus === 'passed'), { pending: catalog.assets.filter((asset) => asset.validationStatus !== 'passed').length })
check('all catalog files exist', (await Promise.all(catalog.assets.map((asset) => exists(path.join(root, asset.relativePath))))).every(Boolean), { total: catalog.assets.length })

const actualGames = [...new Set(catalog.assets.map((asset) => asset.gameId).filter((gameId) => expectedGames.includes(gameId)))].sort()
check('exact seventeen-game coverage', JSON.stringify(actualGames) === JSON.stringify(expectedGames), { expected: expectedGames, actual: actualGames })
for (const gameId of expectedGames) {
  const assets = catalog.assets.filter((asset) => asset.gameId === gameId)
  const required = [
    `games/${gameId}/exports/${gameId}_cover_16x9_dark.webp`,
    `games/${gameId}/exports/${gameId}_cover_16x9_pc.webp`,
    `games/${gameId}/exports/${gameId}_hero_16x9_dark.webp`,
    `games/${gameId}/exports/${gameId}_icon_1x1.png`,
    `games/${gameId}/exports/${gameId}_poster_9x16_textless.webp`,
    `games/${gameId}/exports/${gameId}_poster_16x9_textless.webp`,
    `games/${gameId}/motion/${gameId}_cover_16x9_dynamic.webp`,
    `games/${gameId}/motion/${gameId}_cover_16x9_fallback.webp`,
    `games/${gameId}/motion/${gameId}_result_1x1.json`,
    `games/${gameId}/motion/${gameId}_result_1x1_fallback.webp`,
    `games/${gameId}/video/${gameId}_demo_16x9_muted.mp4`,
    `games/${gameId}/video/${gameId}_demo_16x9_muted.webm`,
    `games/${gameId}/video/${gameId}_poster_16x9.webp`,
    `games/${gameId}/video/${gameId}_mute_16x9.png`,
    `games/${gameId}/video/${gameId}_thumbnail_16x9.webp`,
  ]
  const missing = required.filter((relative) => !assets.some((asset) => asset.relativePath === relative))
  const audioMasters = assets.filter((asset) => asset.assetType === 'audio-master')
  const audioExports = assets.filter((asset) => asset.assetType === 'audio-export')
  const sfxMasters = audioMasters.filter((asset) => asset.variant !== 'ambient')
  check(`${gameId} full set`, missing.length === 0 && assets.filter((asset) => asset.assetType === 'source-art').length === 3 && sfxMasters.length >= 6 && audioMasters.some((asset) => asset.variant === 'ambient') && audioExports.length >= 14, { missing, sourceArt: assets.filter((asset) => asset.assetType === 'source-art').length, sfxMasters: sfxMasters.length, audioMasters: audioMasters.length, audioExports: audioExports.length })
}
const motionAssets = catalog.assets.filter((asset) => ['animated-cover', 'demo-video', 'lottie-result'].includes(asset.assetType))
check('motion and video fallbacks', motionAssets.every((asset) => asset.fallbackAssetId && assetIds.has(asset.fallbackAssetId)), { total: motionAssets.length })

const uiBaselines = [
  ['brand', 'brand', 24],
  ['banner', 'banner', 12],
  ['ui', 'icon', 64],
  ['ui', 'illustration', 16],
  ['ui', 'texture', 24],
  ['ui', 'component', 48],
  ['ui', 'payment-icon', 8],
  ['agent', 'agent', 16],
  ['table-surround', 'table-surround', 12],
]
for (const [gameId, assetType, minimum] of uiBaselines) {
  const count = catalog.assets.filter((asset) => asset.gameId === gameId && asset.assetType === assetType).length
  check(`ui baseline ${gameId}.${assetType}`, count >= minimum, { count, minimum })
}

const contact = JSON.parse(await readFile(path.join(root, 'manifests/contact-sheets/index.json'), 'utf8'))
check('contact sheet coverage', JSON.stringify([...contact.games].sort()) === JSON.stringify(expectedGames) && await exists(path.join(root, 'manifests/contact-sheets/all-games.webp')), { games: contact.games.length })
const reelNames = ['live-table.mp4', 'electronic-lottery.mp4', 'card-sports-fishing.mp4', 'dice-concept.mp4', 'audio-sfx-reel.mp3']
for (const reel of reelNames) check(`preview reel ${reel}`, await exists(path.join(root, 'manifests/preview-reels', reel)), { path: `manifests/preview-reels/${reel}` })

const packageNames = ['brand-ui.tar.gz', 'games-live-table.tar.gz', 'games-electronic-lottery.tar.gz', 'games-card-sports-fishing.tar.gz', 'games-dice-concept.tar.gz']
const packages = []
for (const name of packageNames) {
  const file = path.join(root, 'packages', name)
  const sidecar = `${file}.sha256`
  const expected = (await readFile(sidecar, 'utf8')).trim().split(/\s+/)[0]
  const actual = await digest(file)
  packages.push({ path: `packages/${name}`, bytes: (await stat(file)).size, sha256: actual, checksumPath: `packages/${name}.sha256` })
  check(`package checksum ${name}`, expected === actual, { expected, actual })
}

const failed = checks.filter((entry) => !entry.passed)
const generatedAt = new Date().toISOString()
const audit = { schemaVersion: '1.0.0', generatedAt, passed: checks.length - failed.length, failed: failed.length, checks }
await writeFile(path.join(root, 'manifests/final-audit.json'), JSON.stringify(audit, null, 2))
const delivery = {
  schemaVersion: '1.0.0',
  generatedAt,
  status: failed.length === 0 ? 'ready' : 'blocked',
  counts: { catalogAssets: catalog.assets.length, games: expectedGames.length, packages: packages.length, videoReels: 4, audioReels: 1 },
  manifests: { catalog: 'manifests/catalog.json', validation: 'manifests/validation-report.json', audit: 'manifests/final-audit.json', licenses: 'manifests/licenses.json', recipes: 'manifests/recipes.json' },
  contactSheet: 'manifests/contact-sheets/all-games.webp',
  previewReels: reelNames.map((name) => `manifests/preview-reels/${name}`),
  packages,
  notes: ['Video generation service was unavailable; all demo videos are original deterministic FFmpeg loops with static posters and mute frames.', 'Generator-added cover watermarks are cropped; football scoreboard data is replaced by an opaque textless holographic panel.', 'Untouched source originals remain local under ignored assets/source-originals and are not part of delivery packages.'],
}
await writeFile(path.join(root, 'manifests/delivery.json'), JSON.stringify(delivery, null, 2))
console.log(`audit-passed=${audit.passed} audit-failed=${audit.failed} catalog=${catalog.assets.length} games=${expectedGames.length} packages=${packages.length}`)
if (failed.length > 0) process.exitCode = 1
