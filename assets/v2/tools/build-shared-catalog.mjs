import { createHash } from 'node:crypto'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import {
  expectedSharedAssets,
  validateSharedAssets,
} from './validate-v2.mjs'

const TOOLS_DIR = path.dirname(fileURLToPath(import.meta.url))
const V2_ROOT = path.resolve(TOOLS_DIR, '..')

async function buildAsset(rootDir, expected) {
  const file = path.join(rootDir, expected.relativePath)
  const buffer = await readFile(file)
  const metadata = await sharp(buffer).metadata()
  if (metadata.format !== 'png' || metadata.width !== expected.width || metadata.height !== expected.height) {
    throw new Error(`${expected.relativePath}: dimensions or format mismatch: ${metadata.width}x${metadata.height} ${metadata.format}`)
  }
  const asset = {
    assetId: expected.relativePath.slice(0, -'.png'.length).replaceAll('/', '-').toLowerCase(),
    gameId: 'shared',
    terminal: 'master',
    assetType: expected.assetType,
    relativePath: expected.relativePath,
    width: metadata.width,
    height: metadata.height,
    bytes: buffer.length,
    sha256: createHash('sha256').update(buffer).digest('hex'),
    sourceType: 'ai-generated',
    licenseReference: 'original-generated-assets',
    recipeId: 'batch0-shared',
    variant: expected.variant,
    validationStatus: 'passed',
  }
  return asset
}

export async function buildSharedCatalog(rootDir, catalogPath, generatedAt = new Date().toISOString()) {
  const assets = []
  for (const expected of expectedSharedAssets()) {
    assets.push(await buildAsset(rootDir, expected))
  }
  const validation = await validateSharedAssets(rootDir, assets)
  if (validation.failed > 0) throw new Error(`shared asset validation gate failed: ${validation.errors.join('; ')}`)

  const catalog = { schemaVersion: '2.0.0', generatedAt, assets }
  await mkdir(path.dirname(catalogPath), { recursive: true })
  await writeFile(catalogPath, `${JSON.stringify(catalog, null, 2)}\n`)
  return catalog
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2)
  const option = name => {
    const index = args.indexOf(name)
    return index >= 0 ? args[index + 1] : undefined
  }
  try {
    const rootDir = path.resolve(option('--root') ?? V2_ROOT)
    const catalogPath = path.resolve(option('--catalog') ?? path.join(rootDir, 'manifests/catalog.json'))
    const catalog = await buildSharedCatalog(rootDir, catalogPath)
    console.log(`catalog=${catalog.assets.length}`)
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
