import { mkdir, copyFile, readFile, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

const LEGACY_MARKER = 'frontend-assets'
const PASSTHROUGH_TYPES = new Set(['audio', 'model'])
const LEGACY_CHECKED_KEYS = ['output', 'resourceRoot', 'imageRoot', 'audioRoot', 'modelRoot']
const METADATA_KEYS = new Set(['schemaVersion'])
// terminal ids and gameIds become path segments, so only allow a conservative slug.
const SAFE_SLUG = /^[a-z0-9][a-z0-9._-]*$/i
// Game masters are derived on top of the shared catalog; shared rows are skipped by type.
const DEFAULT_CATALOG_PATHS = ['manifests/catalog.json', 'manifests/game-masters.json']
const SHARED_CATALOG_PATH = 'manifests/catalog.json'
const TERMINAL_SOURCE_TYPE = 'synthesized'
const TERMINAL_LICENSE = 'original-generated-assets'

function isSize(value) {
  return Array.isArray(value) && value.length === 2 && value.every(Number.isFinite)
}

function describe(value) {
  if (value === null) return 'null'
  if (value === undefined) return 'undefined'
  return JSON.stringify(value) ?? String(value)
}

function assertSafeSlug(value, label) {
  if (typeof value !== 'string' || !SAFE_SLUG.test(value)) {
    throw new Error(`unsafe ${label}: ${describe(value)} (expected ${SAFE_SLUG})`)
  }
  return value
}

function normalizeTerminals(config) {
  if (!config || typeof config !== 'object' || Array.isArray(config)) {
    throw new Error('terminal config must be an object or { terminals: [...] }')
  }
  if (Array.isArray(config.terminals)) {
    return config.terminals.map(entry => {
      if (!entry || typeof entry !== 'object' || Array.isArray(entry) || typeof entry.terminal !== 'string' || !entry.terminal) {
        throw new Error('terminal entry requires a terminal id')
      }
      const { terminal, ...rules } = entry
      return [terminal, rules]
    })
  }
  return Object.entries(config)
    .filter(([key]) => !METADATA_KEYS.has(key))
    .map(([terminal, rules]) => {
      if (!rules || typeof rules !== 'object' || Array.isArray(rules)) {
        // A legacy string/array value must fail loudly instead of being dropped.
        throw new Error(`terminal ${terminal} rules must be an object, received ${Array.isArray(rules) ? 'array' : typeof rules}`)
      }
      return [terminal, rules]
    })
}

function assertNoLegacyPaths(terminal, rules) {
  for (const key of LEGACY_CHECKED_KEYS) {
    const value = rules[key]
    if (typeof value === 'string' && value.toLowerCase().includes(LEGACY_MARKER)) {
      throw new Error(`legacy output path rejected for terminal ${terminal}: ${key}=${value}`)
    }
  }
}

function imageTypesFor(rules) {
  if (Array.isArray(rules.assetTypes)) {
    return rules.assetTypes.filter(type => typeof type === 'string' && !PASSTHROUGH_TYPES.has(type))
  }
  // No explicit assetTypes: every key holding a [width, height] pair is an image type.
  return Object.entries(rules)
    .filter(([key, value]) => key !== 'default' && !PASSTHROUGH_TYPES.has(key) && isSize(value))
    .map(([key]) => key)
}

function sizeFor(rules, assetType) {
  if (isSize(rules[assetType])) return rules[assetType]
  if (isSize(rules.default)) return rules.default
  return null
}

function assertResolvableSizes(terminal, rules) {
  if (!Array.isArray(rules.assetTypes)) return
  for (const assetType of imageTypesFor(rules)) {
    if (!sizeFor(rules, assetType)) {
      throw new Error(
        `terminal ${terminal} selects image type ${assetType} but has no [width, height] and no default size`,
      )
    }
  }
}

function resolveUnderBundleRoot(terminalsRoot, segments) {
  const resolved = path.resolve(terminalsRoot, ...segments)
  if (!resolved.startsWith(terminalsRoot + path.sep)) {
    throw new Error(`unsafe output path: ${segments.join('/')}`)
  }
  return resolved
}

function resolveSource(rootResolved, asset) {
  if (typeof asset.relativePath !== 'string' || !asset.relativePath) {
    throw new Error(`asset ${asset.assetId ?? asset.gameId} is missing relativePath`)
  }
  const source = path.resolve(rootResolved, asset.relativePath)
  if (!source.startsWith(rootResolved + path.sep)) {
    throw new Error(`unsafe source path for asset ${asset.assetId ?? asset.gameId}: ${asset.relativePath}`)
  }
  return source
}

function toPosixRelative(rootResolved, absolutePath) {
  return path.relative(rootResolved, absolutePath).split(path.sep).join('/')
}

async function readMetadata(source, cache) {
  if (!cache.has(source)) cache.set(source, await sharp(source).metadata())
  return cache.get(source)
}

function compareAssetId(a, b) {
  const left = String(a?.assetId ?? '')
  const right = String(b?.assetId ?? '')
  if (left < right) return -1
  if (left > right) return 1
  return 0
}

async function loadCatalogs(rootResolved, options) {
  const override = Array.isArray(options.catalogPaths) && options.catalogPaths.length > 0
  const entries = override
    ? options.catalogPaths.map(catalogPath => ({
        file: path.resolve(rootResolved, catalogPath),
        optional: false,
      }))
    : DEFAULT_CATALOG_PATHS.map(catalogPath => ({
        file: path.join(rootResolved, catalogPath),
        optional: catalogPath !== SHARED_CATALOG_PATH,
      }))

  const catalogs = []
  for (const entry of entries) {
    let text
    try {
      text = await readFile(entry.file, 'utf8')
    } catch (error) {
      if (entry.optional && error.code === 'ENOENT') continue
      throw new Error(`cannot read catalog ${entry.file}: ${error.message}`)
    }
    let data
    try {
      data = JSON.parse(text)
    } catch (error) {
      throw new Error(`invalid JSON in catalog ${entry.file}: ${error.message}`)
    }
    catalogs.push({ file: entry.file, data, assets: Array.isArray(data.assets) ? data.assets : [] })
  }
  if (catalogs.length === 0) {
    throw new Error(`no catalogs found under ${rootResolved}`)
  }
  return catalogs
}

// Merge every master row, deduping by assetId (later catalogs win) and sorting for deterministic output.
function mergeMasterAssets(catalogs) {
  const byId = new Map()
  for (const catalog of catalogs) {
    for (const asset of catalog.assets) {
      if (!asset || typeof asset !== 'object' || Array.isArray(asset)) continue
      if (asset.terminal !== 'master') continue
      const key = asset.assetId ?? `${asset.gameId ?? ''}::${asset.relativePath ?? ''}`
      byId.set(key, asset)
    }
  }
  return [...byId.values()].sort(compareAssetId)
}

export async function buildTerminalBundles(rootDir, config, options = {}) {
  const terminals = normalizeTerminals(config)
  // Validate the whole config before touching the catalog or writing any file.
  for (const [terminal, rules] of terminals) {
    assertSafeSlug(terminal, 'terminal id')
    assertNoLegacyPaths(terminal, rules)
    assertResolvableSizes(terminal, rules)
  }

  const rootResolved = path.resolve(rootDir)
  const terminalsRoot = path.join(rootResolved, 'terminals')
  const catalogs = await loadCatalogs(rootResolved, options)
  const masters = mergeMasterAssets(catalogs)
  const files = []
  const terminalAssets = []
  const warnings = []
  const emitted = new Map()
  const metadataCache = new Map()

  function claim(outputPath, origin) {
    const relative = toPosixRelative(rootResolved, outputPath)
    const previous = emitted.get(relative)
    if (previous) {
      throw new Error(`duplicate output for ${origin}: ${relative} (already produced by ${previous})`)
    }
    emitted.set(relative, origin)
    return relative
  }

  for (const [terminal, rules] of terminals) {
    const imageTypes = new Set(imageTypesFor(rules))

    for (const asset of masters) {
      if (!imageTypes.has(asset.assetType)) continue
      const size = sizeFor(rules, asset.assetType)
      if (!size) continue // guarded by assertResolvableSizes for explicit assetTypes
      const origin = `${terminal}/${asset.gameId}/${asset.assetType}`
      assertSafeSlug(asset.gameId, 'gameId')
      assertSafeSlug(asset.assetType, 'image type')

      const [width, height] = size
      const source = resolveSource(rootResolved, asset)
      const out = resolveUnderBundleRoot(terminalsRoot, [terminal, asset.gameId, `${asset.assetType}.png`])
      const relative = claim(out, origin)

      const metadata = await readMetadata(source, metadataCache)
      if (width > metadata.width || height > metadata.height) {
        warnings.push(
          `upscaled ${origin}: master ${metadata.width}x${metadata.height} -> target ${width}x${height}`,
        )
      }

      await mkdir(path.dirname(out), { recursive: true })
      try {
        await sharp(source).resize(width, height, { fit: 'cover' }).png().toFile(out)
      } catch (error) {
        throw new Error(`failed to derive ${origin} from ${asset.relativePath}: ${error.message}`)
      }
      const buffer = await readFile(out)
      const outputMetadata = await sharp(buffer).metadata()
      terminalAssets.push({
        assetId: `${asset.gameId}-${asset.assetType}-${terminal}`,
        gameId: asset.gameId,
        terminal,
        assetType: asset.assetType,
        relativePath: relative,
        width: outputMetadata.width,
        height: outputMetadata.height,
        bytes: buffer.length,
        sha256: createHash('sha256').update(buffer).digest('hex'),
        sourceType: TERMINAL_SOURCE_TYPE,
        licenseReference: TERMINAL_LICENSE,
        validationStatus: 'passed',
      })
      files.push(relative)
    }

    for (const asset of masters) {
      if (!PASSTHROUGH_TYPES.has(asset.assetType)) continue
      const origin = `${terminal}/${asset.gameId}/${asset.assetType}`
      assertSafeSlug(asset.gameId, 'gameId')
      assertSafeSlug(path.basename(asset.relativePath ?? ''), 'master filename')

      const source = resolveSource(rootResolved, asset)
      const out = resolveUnderBundleRoot(terminalsRoot, [terminal, asset.gameId, path.basename(asset.relativePath)])
      const relative = claim(out, origin)

      await mkdir(path.dirname(out), { recursive: true })
      await copyFile(source, out)
      files.push(relative)
    }
  }

  if (files.length === 0 && options.allowEmpty !== true) {
    const selected = terminals
      .map(([terminal, rules]) => `${terminal}:[${imageTypesFor(rules).join(',')}]`)
      .join(' ')
    const catalogFiles = catalogs.map(catalog => catalog.file).join(', ')
    throw new Error(
      `no master assets matched the terminal config (${selected}); catalogs ${catalogFiles} have no matching master rows. Pass { allowEmpty: true } to permit an empty build.`,
    )
  }

  const generatedAt = options.generatedAt
    ?? catalogs.find(catalog => catalog.file !== path.join(rootResolved, SHARED_CATALOG_PATH))?.data.generatedAt
    ?? new Date().toISOString()
  const manifestPath = path.join(terminalsRoot, 'manifest.json')
  await mkdir(terminalsRoot, { recursive: true })
  await writeFile(manifestPath, JSON.stringify({ schemaVersion: '2.0.0', files }, null, 2))

  const catalogAssets = [...terminalAssets].sort(compareAssetId)
  await writeFile(
    path.join(terminalsRoot, 'catalog.json'),
    JSON.stringify({ schemaVersion: '2.0.0', generatedAt, assets: catalogAssets }, null, 2),
  )

  const finalAssetsById = new Map()
  const sharedCatalogFile = path.join(rootResolved, SHARED_CATALOG_PATH)
  for (const catalog of catalogs) {
    // The shared catalog only feeds derivation; catalog-final holds game masters + terminals.
    if (catalog.file === sharedCatalogFile) continue
    for (const asset of catalog.assets) {
      if (!asset?.assetId || asset.terminal !== 'master' || asset.gameId === 'shared') continue
      finalAssetsById.set(asset.assetId, { ...asset })
    }
  }
  for (const asset of catalogAssets) finalAssetsById.set(asset.assetId, { ...asset })

  const finalPath = path.join(rootResolved, 'manifests/catalog-final.json')
  await mkdir(path.dirname(finalPath), { recursive: true })
  await writeFile(
    finalPath,
    JSON.stringify(
      { schemaVersion: '2.0.0', generatedAt, assets: [...finalAssetsById.values()].sort(compareAssetId) },
      null,
      2,
    ),
  )

  return { files, warnings, catalog: catalogAssets }
}

const toolDir = path.dirname(fileURLToPath(import.meta.url))
if (process.argv[1] && path.resolve(process.argv[1]) === path.join(toolDir, 'build-terminal-bundles.mjs')) {
  const rootDir = process.argv[2] ? path.resolve(process.argv[2]) : path.resolve(toolDir, '..')
  const terminalMap = JSON.parse(await readFile(path.join(rootDir, 'manifests/terminal-map.json'), 'utf8'))
  const { files, warnings } = await buildTerminalBundles(rootDir, terminalMap)
  for (const warning of warnings) console.warn(`warning: ${warning}`)
  console.log(`built ${files.length} terminal files under ${path.join(rootDir, 'terminals')}`)
}
