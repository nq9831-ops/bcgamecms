import { readdir, readFile, mkdir, writeFile } from 'node:fs/promises'
import path from 'node:path'
import sharp from 'sharp'

const root = path.resolve(process.argv[process.argv.indexOf('--root') + 1] ?? 'assets')
const gamesDir = path.join(root, 'games')
const outputDir = path.join(root, 'manifests', 'contact-sheets')
await mkdir(gamesDir, { recursive: true })
await mkdir(outputDir, { recursive: true })

const games = (await readdir(gamesDir, { withFileTypes: true }))
  .filter((entry) => entry.isDirectory())
  .map((entry) => entry.name)

for (const game of games) {
  const cover = path.join(gamesDir, game, 'exports', `${game}_cover_16x9_dark.webp`)
  try {
    await sharp(cover).resize(480, 270).webp().toFile(path.join(outputDir, `${game}.webp`))
  } catch {
    // Missing covers are reported by validate-assets; contact sheet generation skips them.
  }
}

const files = (await readdir(outputDir)).filter((file) => file.endsWith('.webp') && file !== 'all-games.webp').sort()
const columns = 4
const rows = Math.max(1, Math.ceil(files.length / columns))
const sheet = sharp({ create: { width: columns * 480, height: rows * 300, channels: 3, background: '#080D18' } })
const composites = []
for (let i = 0; i < files.length; i++) {
  const buffer = await readFile(path.join(outputDir, files[i]))
  composites.push({ input: buffer, left: (i % columns) * 480, top: Math.floor(i / columns) * 300 })
}
await sheet.composite(composites).webp().toFile(path.join(outputDir, 'all-games.webp'))
await writeFile(path.join(outputDir, 'index.json'), JSON.stringify({ games: files.map((f) => f.replace('.webp', '')) }, null, 2))
console.log(`contact-sheets=${files.length}`)
