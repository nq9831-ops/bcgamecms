import { createHash } from 'node:crypto'
import { readFile, readdir, stat } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

export const FINAL_GAMES = ['speed-baccarat','classic-baccarat','lucky-baccarat','dragon-tiger','dice.sicbo','canada28','aviator','lucky-racing','fruit-machine','mahjong']
export const TERMINALS = ['h5','web','android','ios','harmony']

const CARD_RANKS = ['A','2','3','4','5','6','7','8','9','10','J','Q','K']
const CARD_SUITS = ['spades','hearts','clubs','diamonds']
const CHIP_NAMES = ['ivory','red','blue','black','green','gold']
const DICE_NAMES = ['ivory-die','obsidian-die','jade-die','glass-cup']
const ICON_NAMES = [
  'back','search','wallet','deposit','withdraw','records','gift','profile','support','kyc',
  'favorite','share','settings','language','notification','security','limit','cooldown',
  'self-exclusion','bank-card','agent','report','qr','invite','error','warning','success',
  'info','lock','eye',
]
const COMPONENT_NAMES = [
  'button-primary','button-secondary','button-danger','button-disabled','input-default',
  'input-focus','input-error','input-disabled','switch-on','switch-off','switch-disabled',
  'countdown-warning','badge-success','badge-warning','badge-danger','toast-success',
]

export const SHARED_ASSET_GROUPS = [
  ...CARD_SUITS.map(suit => ({
    directory: `shared/cards/${suit}`,
    names: CARD_RANKS,
    width: 1024,
    height: 1024,
    variant: 'opaque',
    assetType: 'playing-card',
  })),
  { directory: 'shared/chips', names: CHIP_NAMES, width: 512, height: 512, variant: 'transparent', assetType: 'chip' },
  { directory: 'shared/dice', names: DICE_NAMES, width: 512, height: 512, variant: 'transparent' },
  {
    directory: 'shared/results',
    names: [
      ...Array.from({ length: 28 }, (_, index) => `number-ball-${String(index).padStart(2, '0')}`),
      ...Array.from({ length: 10 }, (_, index) => `digit-${index}`),
    ],
    width: 512,
    height: 512,
    variant: 'transparent',
  },
  { directory: 'shared/ui/icons', names: ICON_NAMES, width: 512, height: 512, variant: 'transparent', assetType: 'ui-icon' },
  { directory: 'shared/ui/components', names: COMPONENT_NAMES, width: 512, height: 512, variant: 'transparent', assetType: 'ui-component' },
]

export function expectedSharedAssets() {
  return SHARED_ASSET_GROUPS.flatMap(group => group.names.map(filename => {
    const relativePath = `${group.directory}/${filename}.png`
    const name = path.basename(filename, '.png')
    const assetType = group.assetType ?? (group.directory === 'shared/dice'
      ? (name.endsWith('-die') ? 'die' : 'dice-cup')
      : (name.startsWith('digit-') ? 'digit' : 'number-ball'))
    return {
      directory: group.directory,
      filename: `${filename}.png`,
      relativePath,
      width: group.width,
      height: group.height,
      variant: group.variant,
      assetType,
    }
  }))
}

export function validateSharedManifest(assets) {
  const errors = []
  if (!Array.isArray(assets)) return ['shared catalog assets must be an array']
  if (assets.length !== 146) errors.push(`expected 146 shared assets, got ${assets.length}`)
  const expected = expectedSharedAssets()
  const expectedByPath = new Map(expected.map(asset => [asset.relativePath, asset]))
  const seen = new Set()
  const seenAssetIds = new Set()
  for (const asset of assets) {
    if (typeof asset?.assetId !== 'string' || !/^[a-z0-9.-]+$/.test(asset.assetId)) {
      errors.push(`assetId must match ^[a-z0-9.-]+$, got '${asset?.assetId}'`)
    } else if (seenAssetIds.has(asset.assetId)) {
      errors.push(`duplicate shared assetId: ${asset.assetId}`)
    } else {
      seenAssetIds.add(asset.assetId)
    }
    const relativePath = asset?.relativePath
    if (typeof relativePath !== 'string') {
      errors.push('shared asset has no relativePath')
      continue
    }
    if (seen.has(relativePath)) errors.push(`duplicate shared relativePath: ${relativePath}`)
    seen.add(relativePath)
    if (!expectedByPath.has(relativePath)) errors.push(`unexpected shared relativePath: ${relativePath}`)
  }
  for (const asset of expected) {
    if (!seen.has(asset.relativePath)) errors.push(`missing shared relativePath: ${asset.relativePath}`)
  }
  for (const group of SHARED_ASSET_GROUPS) {
    const count = assets.filter(asset => asset?.relativePath?.startsWith(`${group.directory}/`)).length
    if (count !== group.names.length) {
      errors.push(`${group.directory}: expected ${group.names.length} shared assets, got ${count}`)
    }
  }
  return errors
}

export async function validateSharedAssetFiles(rootDir) {
  const errors = []
  for (const group of SHARED_ASSET_GROUPS) {
    const directory = path.join(rootDir, group.directory)
    let filenames
    try {
      filenames = (await readdir(directory, { withFileTypes: true }))
        .filter(entry => entry.isFile() && entry.name.endsWith('.png'))
        .map(entry => entry.name)
        .sort()
    } catch (error) {
      errors.push(`missing shared asset directory ${group.directory}: ${error.message}`)
      continue
    }
    const expected = group.names.map(name => `${name}.png`).sort()
    if (JSON.stringify(filenames) !== JSON.stringify(expected)) {
      errors.push(`${group.directory}: shared PNG filenames mismatch; expected ${expected.join(',')}`)
    }
    for (const filename of expected) {
      const file = path.join(directory, filename)
      try {
        const metadata = await sharp(file).metadata()
        if (metadata.format !== 'png') errors.push(`${group.directory}/${filename}: expected PNG`)
        if (metadata.width !== group.width || metadata.height !== group.height) {
          errors.push(`${group.directory}/${filename}: dimensions ${metadata.width}x${metadata.height}; expected ${group.width}x${group.height}`)
        }
      } catch (error) {
        errors.push(`${group.directory}/${filename}: missing or unreadable: ${error.message}`)
      }
    }
  }
  return errors
}

export function validateGameCoverage(assets) {
  const errors = []
  for (const gameId of FINAL_GAMES) {
    if (!assets.some(a => a.gameId === gameId)) errors.push(`missing game: ${gameId}`)
  }
  for (const gameId of new Set(assets.map(a => a.gameId))) {
    if (!FINAL_GAMES.includes(gameId)) errors.push(`cancelled game present: ${gameId}`)
  }
  return errors
}

export function validateTerminalCoverage(assets) {
  const errors = []
  for (const terminal of TERMINALS) {
    for (const gameId of FINAL_GAMES) {
      if (!assets.some(a => a.gameId === gameId && a.terminal === terminal)) errors.push(`missing terminal asset: ${gameId}/${terminal}`)
    }
  }
  return errors
}

export function validateNoLegacyReferences(assets) {
  return assets.flatMap(a => /(^|\/)frontend-assets|(^|\/)assets\/(games|shared|brand)\//.test(a.relativePath)
    ? [`legacy reference: ${a.assetId} -> ${a.relativePath}`]
    : [])
}

export async function validateGlb(rootDir, asset) {
  const file = path.join(rootDir, asset.relativePath)
  const info = await stat(file)
  if (info.size < 20) return ['empty or truncated glb']
  const buffer = await readFile(file)
  if (buffer.toString('ascii',0,4) !== 'glTF') return ['invalid glb magic']
  const version = buffer.readUInt32LE(4)
  const declared = buffer.readUInt32LE(8)
  if (version !== 2) return [`unsupported glb version: ${version}`]
  if (declared !== buffer.length) return ['glb length mismatch']
  const jsonLength = buffer.readUInt32LE(12)
  const jsonType = buffer.toString('ascii',16,20)
  if (jsonType !== 'JSON') return ['missing glb json chunk']
  const jsonStart = 20
  const jsonEnd = jsonStart + jsonLength
  if (jsonEnd > buffer.length) return ['truncated glb json chunk']
  const gltf = JSON.parse(buffer.toString('utf8',jsonStart,jsonEnd))
  if (gltf.asset?.version !== '2.0') return ['invalid gltf asset version']
  if (!Array.isArray(gltf.meshes) || gltf.meshes.length === 0) return ['glb has no meshes']
  if (!Array.isArray(gltf.materials) || gltf.materials.length === 0) return ['glb has no materials']
  return []
}

export async function validatePngAlpha(rootDir, asset) {
  const file = path.join(rootDir, asset.relativePath)
  const metadata = await sharp(file).metadata()
  if (!metadata.hasAlpha) return ['transparent png has no alpha channel']
  const { data, info } = await sharp(file).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
  let visible = 0
  for (let i = 3; i < data.length; i += info.channels) if (data[i] > 0) visible++
  if (visible === 0) return ['transparent png has no visible pixels']
  return []
}

async function validateSharedAsset(rootDir, asset, expected) {
  const errors = []
  const requiredMetadata = {
    gameId: 'shared',
    terminal: 'master',
    sourceType: 'ai-generated',
    licenseReference: 'original-generated-assets',
    recipeId: 'batch0-shared',
    validationStatus: 'passed',
    variant: expected.variant,
  }
  for (const [field, value] of Object.entries(requiredMetadata)) {
    if (asset[field] !== value) errors.push(`${field} must be '${value}', got '${asset[field]}'`)
  }
  if (typeof asset.assetType !== 'string' || asset.assetType.trim() === '') {
    errors.push(`assetType must be a non-empty string, got '${asset.assetType}'`)
  } else if (asset.assetType !== expected.assetType) {
    errors.push(`assetType must be '${expected.assetType}', got '${asset.assetType}'`)
  }
  if (!Number.isInteger(asset.bytes) || asset.bytes <= 0) errors.push('bytes must be a positive integer')
  if (typeof asset.sha256 !== 'string' || !/^[a-f0-9]{64}$/.test(asset.sha256)) errors.push('sha256 must be a 64-character lowercase SHA-256')
  if (asset.width !== expected.width || asset.height !== expected.height) {
    errors.push(`dimensions metadata ${asset.width}x${asset.height}; expected ${expected.width}x${expected.height}`)
  }
  try {
    const file = path.join(rootDir, asset.relativePath)
    const buffer = await readFile(file)
    if (buffer.length !== asset.bytes) errors.push(`${asset.relativePath}: byte count mismatch: catalog ${asset.bytes}, file ${buffer.length}`)
    const sha256 = createHash('sha256').update(buffer).digest('hex')
    if (sha256 !== asset.sha256) errors.push(`${asset.relativePath}: SHA-256 mismatch: catalog ${asset.sha256}, file ${sha256}`)
    const metadata = await sharp(buffer).metadata()
    if (metadata.format !== 'png') errors.push(`expected PNG, got ${metadata.format}`)
    if (metadata.width !== expected.width || metadata.height !== expected.height) {
      errors.push(`dimensions mismatch: file ${metadata.width}x${metadata.height}, expected ${expected.width}x${expected.height}`)
    }
    if (expected.variant === 'transparent') errors.push(...await validatePngAlpha(rootDir, asset))
    if (expected.variant === 'opaque' && metadata.hasAlpha) errors.push('opaque playing card must not have an alpha channel')
  } catch (error) {
    errors.push(`missing or unreadable: ${asset.relativePath}: ${error.message}`)
  }
  return errors
}

export async function validateSharedAssets(rootDir, assets) {
  const expectedByPath = new Map(expectedSharedAssets().map(asset => [asset.relativePath, asset]))
  const globalErrors = [
    ...validateSharedManifest(assets),
    ...await validateSharedAssetFiles(rootDir),
    ...validateNoLegacyReferences(assets),
  ]
  const results = []
  for (const asset of assets) {
    const assetErrors = []
    try {
      const expected = expectedByPath.get(asset?.relativePath)
      if (!expected) assetErrors.push(`unexpected shared relativePath: ${asset?.relativePath}`)
      else assetErrors.push(...await validateSharedAsset(rootDir, asset, expected))
    } catch (error) {
      assetErrors.push(`missing or unreadable: ${asset?.relativePath}: ${error.message}`)
    }
    results.push({ assetId: asset?.assetId, errors: assetErrors })
  }
  const errors = [...globalErrors, ...results.filter(result => result.errors.length).map(result => `${result.assetId}: ${result.errors.join('; ')}`)]
  return {
    passed: results.filter(result => result.errors.length === 0).length,
    failed: errors.length,
    errors,
  }
}

export async function validateCatalog(rootDir, catalogPath, { requireTerminals = false, requireGames = true, scope = 'all' } = {}) {
  const catalog = JSON.parse(await readFile(catalogPath,'utf8'))
  const assets = Array.isArray(catalog.assets) ? catalog.assets : []
  const shared = scope === 'shared' || (scope === 'all' && !requireGames && !requireTerminals)
  if (shared) return validateSharedAssets(rootDir, assets)
  const globalErrors = [
    ...(requireGames ? validateGameCoverage(assets) : []),
    ...validateNoLegacyReferences(assets),
    ...(requireTerminals ? validateTerminalCoverage(assets) : []),
  ]
  const results = []
  for (const asset of assets) {
    const assetErrors = []
    try {
      await stat(path.join(rootDir, asset.relativePath))
      if (asset.relativePath.endsWith('.glb')) assetErrors.push(...await validateGlb(rootDir,asset))
      if (asset.relativePath.endsWith('.png') && asset.variant === 'transparent') assetErrors.push(...await validatePngAlpha(rootDir,asset))
    } catch (error) {
      assetErrors.push(`missing or unreadable: ${asset.relativePath}: ${error.message}`)
    }
    results.push({ assetId: asset.assetId, errors: assetErrors })
  }
  const errors = [...globalErrors, ...results.filter(r => r.errors.length).map(r => `${r.assetId}: ${r.errors.join('; ')}`)]
  return {
    passed: results.filter(r => r.errors.length === 0).length,
    failed: errors.length,
    errors
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2)
  const option = name => {
    const index = args.indexOf(name)
    return index >= 0 ? args[index + 1] : undefined
  }
  const v2Root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
  const root = path.resolve(option('--root') ?? v2Root)
  const catalog = path.resolve(option('--catalog') ?? path.join(v2Root, 'manifests/catalog.json'))
  const scope = option('--scope') ?? 'all'
  const requireTerminals = args.includes('--final') && scope !== 'shared'
  const requireGames = scope !== 'shared'
  const result = await validateCatalog(root, catalog, { requireTerminals, requireGames, scope })
  console.log(JSON.stringify(result, null, 2))
  if (result.failed > 0) process.exitCode = 1
}
