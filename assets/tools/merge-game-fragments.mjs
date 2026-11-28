import { mkdir, readdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export function mergeAssets(catalogAssets, incoming) {
  const byId = new Map()
  for (const asset of incoming) {
    const previous = byId.get(asset.assetId)
    if (previous && JSON.stringify(previous) !== JSON.stringify(asset)) throw new Error(`conflicting fragment entries for ${asset.assetId}`)
    byId.set(asset.assetId, asset)
  }
  const replaced = new Set()
  const merged = catalogAssets.map((asset) => {
    const next = byId.get(asset.assetId)
    if (!next) return asset
    replaced.add(asset.assetId)
    byId.delete(asset.assetId)
    return next
  })
  merged.push(...byId.values())
  return { assets: merged, replaced: replaced.size, added: byId.size }
}

async function main() {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')
  const args = process.argv.slice(2)
  const batchIndex = args.indexOf('--batch')
  const batchId = batchIndex >= 0 ? args[batchIndex + 1] : undefined
  const catalogPath = path.join(root, 'manifests/catalog.json')
  const fragmentDir = path.join(root, 'manifests/fragments')
  const catalog = JSON.parse(await readFile(catalogPath, 'utf8'))
  let files = []
  try {
    files = (await readdir(fragmentDir)).filter((file) => file.endsWith('.json')).sort()
  } catch (error) {
    if (error.code !== 'ENOENT') throw error
  }
  const fragments = await Promise.all(files.map(async (file) => JSON.parse(await readFile(path.join(fragmentDir, file), 'utf8'))))
  const incoming = fragments.filter((fragment) => !batchId || fragment.batchId === batchId).flatMap((fragment) => fragment.assets)
  const result = mergeAssets(catalog.assets, incoming)
  await mkdir(path.dirname(catalogPath), { recursive: true })
  await writeFile(catalogPath, JSON.stringify({ ...catalog, generatedAt: new Date().toISOString(), assets: result.assets }, null, 2))
  console.log(`incoming=${incoming.length} replaced=${result.replaced} added=${result.added} total=${result.assets.length}`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await main()
