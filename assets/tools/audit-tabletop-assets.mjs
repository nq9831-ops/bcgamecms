import { readFile, stat, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import { TABLE_TOP_ASSETS } from '../games/dice-sicbo/source/tabletop-asset-registry.mjs'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')
const outDir = path.join(root, 'games/dice-sicbo/exports/tabletop')
const manifest = JSON.parse(await readFile(path.join(outDir, 'manifest.json'), 'utf8'))
const checks = []
const check = (name, passed, details = {}) => checks.push({ name, passed: Boolean(passed), details })
const digest = async (file) => createHash('sha256').update(await readFile(file)).digest('hex')

check('64 registered assets', manifest.assetCount === 64 && TABLE_TOP_ASSETS.length === 64, { manifest: manifest.assetCount, registry: TABLE_TOP_ASSETS.length })
check('unique manifest ids', new Set(manifest.assets.map((asset) => asset.id)).size === 64)
check('registry matches manifest', JSON.stringify(manifest.assets.map((asset) => asset.id).sort()) === JSON.stringify(TABLE_TOP_ASSETS.map((asset) => asset.id).sort()))
const board = await sharp(path.join(outDir, 'board.png')).metadata()
check('3840x2160 board', board.width === 3840 && board.height === 2160, { width: board.width, height: board.height })
check('board checksum', manifest.board.pngSha256 === await digest(path.join(outDir, 'board.png')))
check('board webp exists', (await stat(path.join(outDir, 'board.webp'))).isFile())
for (const asset of manifest.assets) {
  const png = await sharp(path.join(outDir, asset.png)).metadata()
  const pixels = await sharp(path.join(outDir, asset.png)).ensureAlpha().raw().toBuffer()
  let visiblePixels = 0
  for (let index = 3; index < pixels.length; index += 4) if (pixels[index] > 0) visiblePixels++
  const glb = await readFile(path.join(outDir, asset.glb))
  const glbJsonLength = glb.readUInt32LE(12)
  const glbJson = JSON.parse(glb.subarray(20, 20 + glbJsonLength).toString())
  check(`${asset.id} png`, png.width === 1024 && png.height === 1024 && png.hasAlpha && visiblePixels > 100, { width: png.width, height: png.height, alpha: png.hasAlpha, visiblePixels })
  check(`${asset.id} glb`, glb.subarray(0, 4).toString() === 'glTF' && glbJson.meshes?.length > 0, { bytes: glb.length, meshes: glbJson.meshes?.length ?? 0 })
  check(`${asset.id} hashes`, asset.pngSha256 === await digest(path.join(outDir, asset.png)) && asset.glbSha256 === await digest(path.join(outDir, asset.glb)))
}
const sums = await readFile(path.join(outDir, 'SHA256SUMS'), 'utf8')
const sumLines = sums.trim().split('\n')
check('checksum sidecar complete', sumLines.length === 131, { lines: sumLines.length })
for (const line of sumLines) {
  const [hash, relative] = line.split(/\s+/)
  check(`checksum ${relative}`, hash === await digest(path.join(outDir, relative)))
}
const failed = checks.filter((entry) => !entry.passed)
const report = { schemaVersion: '1.0.0', generatedAt: new Date().toISOString(), passed: checks.length - failed.length, failed: failed.length, checks }
await writeFile(path.join(outDir, 'audit.json'), JSON.stringify(report, null, 2))
console.log(`tabletop-audit passed=${report.passed} failed=${report.failed}`)
if (failed.length) process.exitCode = 1
