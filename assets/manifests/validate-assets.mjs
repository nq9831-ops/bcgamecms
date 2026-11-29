import { mkdir, readFile, realpath, stat, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { validateAsset } from '../tools/validate-assets.mjs'

function escapesRoot(root, absolute) {
  const relative = path.relative(root, absolute)
  return relative === '..' || relative.startsWith(`..${path.sep}`) || path.isAbsolute(relative)
}

export function safeAssetPath(rootDir, relativePath) {
  if (typeof relativePath !== 'string' || relativePath.trim() === '') {
    throw new Error('asset path must be a non-empty string')
  }
  if (path.isAbsolute(relativePath)) throw new Error(`asset path must be relative: ${relativePath}`)
  if (relativePath.includes('\\')) throw new Error(`asset path must not contain backslashes: ${relativePath}`)
  if (relativePath.includes('\0')) throw new Error('asset path must not contain NUL')

  const root = path.resolve(rootDir)
  const absolute = path.resolve(root, relativePath)
  if (escapesRoot(root, absolute)) {
    throw new Error(`asset path escapes root: ${relativePath}`)
  }
  return absolute
}

export function validateSvg(text, asset) {
  const errors = []
  const source = text.replace(/<!--[\s\S]*?-->/g, '')
  const reject = (pattern, message) => {
    if (pattern.test(source)) errors.push(message)
  }

  reject(/<!DOCTYPE/i, 'SVG DOCTYPE is not allowed')
  reject(/<!ENTITY/i, 'SVG entity declarations are not allowed')
  reject(/<\?xml-stylesheet\b/i, 'SVG XML stylesheets are not allowed')
  reject(/<\s*(?:script|foreignObject|iframe|object|embed)\b/i, 'SVG active elements are not allowed')
  reject(/\son[a-z]+\s*=/i, 'SVG event handler attributes are not allowed')
  reject(/javascript\s*:/i, 'SVG javascript URLs are not allowed')
  reject(/vbscript\s*:/i, 'SVG vbscript URLs are not allowed')
  reject(/data\s*:\s*text\/html/i, 'SVG data:text/html URLs are not allowed')
  reject(/data\s*:\s*image\/svg\+xml/i, 'SVG data:image/svg+xml URLs are not allowed')
  reject(/@import\b/i, 'SVG CSS @import is not allowed')
  reject(/expression\s*\(/i, 'SVG CSS expression() is not allowed')

  for (const match of source.matchAll(/url\s*\(\s*(['"]?)(.*?)\1\s*\)/gi)) {
    if (!/^#[^\s]+$/.test(match[2].trim())) errors.push('SVG url() must reference a local fragment')
  }
  for (const match of source.matchAll(/(?:^|\s)(?:xlink:)?href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+))/gi)) {
    const value = match[1] ?? match[2] ?? match[3]
    if (!value.trim().startsWith('#')) errors.push('SVG href must reference a local fragment')
  }

  if (asset?.width != null || asset?.height != null) {
    const rootTag = source.match(/<svg\b(?:[^>"']|"[^"]*"|'[^']*')*>/i)?.[0] ?? ''
    const attributes = new Map()
    for (const match of rootTag.matchAll(/([^\s=/>]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g)) {
      attributes.set(match[1].toLowerCase(), match[2] ?? match[3] ?? match[4] ?? '')
    }

    const viewBox = attributes.get('viewbox')
    let actualWidth
    let actualHeight
    if (viewBox) {
      const values = viewBox.trim().split(/[\s,]+/).map(Number)
      if (values.length === 4 && values.every(Number.isFinite)) {
        actualWidth = values[2]
        actualHeight = values[3]
      }
    } else {
      const numericLength = /^\s*([+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?)\s*(?:px)?\s*$/i
      const width = attributes.get('width')
      const height = attributes.get('height')
      if (width) actualWidth = Number(width.match(numericLength)?.[1])
      if (height) actualHeight = Number(height.match(numericLength)?.[1])
    }
    if (asset.width != null && (!Number.isFinite(actualWidth) || actualWidth !== asset.width)) {
      errors.push(`SVG width mismatch: ${actualWidth ?? 'unknown'} != ${asset.width}`)
    }
    if (asset.height != null && (!Number.isFinite(actualHeight) || actualHeight !== asset.height)) {
      errors.push(`SVG height mismatch: ${actualHeight ?? 'unknown'} != ${asset.height}`)
    }
  }
  return errors
}

export async function validateCatalogAsset(rootDir, asset) {
  const errors = []
  let absolute
  try {
    absolute = safeAssetPath(rootDir, asset?.relativePath)
  } catch (error) {
    errors.push(error.message)
  }

  if (typeof asset?.sha256 !== 'string' || !/^[a-f0-9]{64}$/.test(asset.sha256)) {
    errors.push('sha256 must be 64 lowercase hexadecimal characters')
  }
  if (!absolute) return errors

  let canonicalRoot
  let canonicalTarget
  try {
    canonicalRoot = await realpath(path.resolve(rootDir))
    try {
      canonicalTarget = await realpath(absolute)
    } catch (error) {
      if (error.code !== 'ENOENT') throw error
      canonicalTarget = path.resolve(canonicalRoot, asset.relativePath)
    }
  } catch (error) {
    errors.push(`asset path validation failed: ${error.message}`)
    return errors
  }

  if (escapesRoot(canonicalRoot, canonicalTarget)) {
    errors.push(`asset path escapes root via symlink: ${asset.relativePath}`)
    return errors
  }

  try {
    errors.push(...await validateAsset(canonicalRoot, asset))
  } catch (error) {
    errors.push(`asset validation failed: ${error.message}`)
  }

  let info
  try {
    info = await stat(canonicalTarget)
  } catch {
    return errors
  }
  if (info.isFile()) {
    if (!Number.isFinite(asset.bytes)) {
      errors.push('bytes must be a finite number')
    } else if (info.size !== asset.bytes) {
      errors.push(`byte size mismatch: ${info.size} != ${asset.bytes}`)
    }

    if (path.extname(asset.relativePath).toLowerCase() === '.svg') {
      try {
        errors.push(...validateSvg(await readFile(canonicalTarget, 'utf8'), asset))
      } catch (error) {
        errors.push(`SVG read failed: ${error.message}`)
      }
    }
  }
  return errors
}

export async function validateCatalog(rootDir, manifestPath) {
  const manifest = JSON.parse(await readFile(manifestPath, 'utf8'))
  if (manifest?.schemaVersion !== '1.0.0') throw new Error('manifest schemaVersion must be 1.0.0')
  if (!Array.isArray(manifest.assets)) throw new Error('manifest assets must be an array')

  const errors = []
  let passed = 0
  for (const asset of manifest.assets) {
    const assetErrors = await validateCatalogAsset(rootDir, asset)
    if (assetErrors.length === 0) passed += 1
    else errors.push({ assetId: asset?.assetId, errors: assetErrors })
  }
  return {
    passed,
    failed: manifest.assets.length - passed,
    errors,
    generatedAt: new Date().toISOString(),
  }
}

function parseArgs(args) {
  const options = { root: 'assets', manifest: 'assets/manifests/catalog.json', report: undefined }
  const flags = new Set(['--root', '--manifest', '--report'])
  for (let index = 0; index < args.length; index += 1) {
    const flag = args[index]
    if (!flags.has(flag)) throw new Error(`unknown argument: ${flag}`)
    const value = args[index + 1]
    if (!value || value.startsWith('--')) throw new Error(`missing value for ${flag}`)
    options[flag.slice(2)] = path.resolve(value)
    index += 1
  }
  return options
}

async function reportMatchesManifest(reportPath, manifestPath) {
  const manifest = await realpath(manifestPath)
  let report
  try {
    report = await realpath(reportPath)
  } catch (error) {
    if (error.code !== 'ENOENT') throw error
    report = path.join(await realpath(path.dirname(reportPath)), path.basename(reportPath))
  }
  return report === manifest
}

async function main() {
  let options
  try {
    options = parseArgs(process.argv.slice(2))
  } catch (error) {
    console.error(error.message)
    process.exitCode = 2
    return
  }

  let report
  try {
    report = await validateCatalog(options.root, options.manifest)
  } catch (error) {
    console.error(`manifest error: ${error.message}`)
    process.exitCode = 2
    return
  }

  if (options.report) {
    try {
      await mkdir(path.dirname(options.report), { recursive: true })
      if (await reportMatchesManifest(options.report, options.manifest)) {
        throw new Error('report path must not overwrite manifest')
      }
      await writeFile(options.report, `${JSON.stringify(report, null, 2)}\n`)
    } catch (error) {
      console.error(`report error: ${error.message}`)
      process.exitCode = 2
      return
    }
    console.log(`passed=${report.passed} failed=${report.failed}`)
  } else {
    console.log(JSON.stringify(report, null, 2))
  }
  if (report.failed > 0) process.exitCode = 1
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  await main()
}
