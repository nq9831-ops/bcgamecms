import { readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')
const catalogPath = path.join(root, 'manifests/catalog.json')
const catalog = JSON.parse(await readFile(catalogPath, 'utf8'))
const replacements = new Map()
for (const asset of catalog.assets) {
  const next = `${asset.gameId}.${asset.assetType}.${path.basename(asset.relativePath)}`
  if (!replacements.has(asset.assetId)) replacements.set(asset.assetId, new Set())
  replacements.get(asset.assetId).add(next)
  asset.assetId = next
}
for (const asset of catalog.assets) {
  if (!asset.fallbackAssetId) continue
  const candidates = replacements.get(asset.fallbackAssetId)
  if (candidates?.size === 1) asset.fallbackAssetId = [...candidates][0]
}
const unique = new Set(catalog.assets.map((asset) => asset.assetId))
if (unique.size !== catalog.assets.length) throw new Error(`asset ids remain ambiguous: ${catalog.assets.length - unique.size} duplicates`)
await writeFile(catalogPath, JSON.stringify(catalog, null, 2))
console.log(`normalized=${catalog.assets.length} unique=${unique.size}`)
