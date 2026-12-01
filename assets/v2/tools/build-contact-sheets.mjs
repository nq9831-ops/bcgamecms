import { mkdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

const root = path.resolve(process.argv[process.argv.indexOf('--root') + 1] ?? path.join(path.dirname(fileURLToPath(import.meta.url)), '..'))
const catalogPath = path.join(root, 'manifests/game-masters.json')
const outDir = path.join(root, 'manifests/contact-sheets')
await mkdir(outDir, { recursive: true })

const catalog = JSON.parse(await readFile(catalogPath, 'utf8'))
const covers = (catalog.assets ?? [])
  .filter(asset => asset.assetType === 'cover' && asset.terminal === 'master')
  .sort((a, b) => a.gameId.localeCompare(b.gameId))
if (covers.length === 0) throw new Error('no master covers found in game-masters.json')

const columns = 4
const tileW = 480
const tileH = 300
const imageH = 270
const rows = Math.ceil(covers.length / columns)
const composites = []
for (let i = 0; i < covers.length; i++) {
  const cover = covers[i]
  const left = (i % columns) * tileW
  const top = Math.floor(i / columns) * tileH
  const coverBuffer = await sharp(path.join(root, cover.relativePath))
    .resize(tileW, imageH, { fit: 'cover' })
    .png()
    .toBuffer()
  composites.push({ input: coverBuffer, left, top })
  const label = Buffer.from(`<svg width="${tileW}" height="30" xmlns="http://www.w3.org/2000/svg">
    <rect width="100%" height="100%" fill="#0A101C"/>
    <text x="12" y="21" font-family="Helvetica, Arial, sans-serif" font-size="16" fill="#E8EEF8">${cover.gameId}</text>
  </svg>`)
  composites.push({ input: label, left, top: top + imageH })
}

await sharp({ create: { width: columns * tileW, height: rows * tileH, channels: 3, background: '#0A101C' } })
  .composite(composites)
  .webp({ quality: 90 })
  .toFile(path.join(outDir, 'all-games.webp'))
await writeFile(path.join(outDir, 'index.json'), JSON.stringify({ games: covers.map(cover => cover.gameId) }, null, 2) + '\n')
console.log(`games=${covers.length}`)
