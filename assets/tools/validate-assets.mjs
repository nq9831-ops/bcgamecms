import { readFile, stat, writeFile, mkdir } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { execFileSync } from 'node:child_process'
import sharp from 'sharp'

const imageExtensions = new Set(['.png', '.webp', '.avif', '.jpg', '.jpeg'])
const videoExtensions = new Set(['.mp4', '.webm'])
const audioExtensions = new Set(['.wav', '.mp3', '.ogg'])
let ffprobeBinaryPromise

function extension(file) {
  return path.extname(file).toLowerCase()
}

function sha256(buffer) {
  return createHash('sha256').update(buffer).digest('hex')
}

async function resolveFfprobe() {
  if (!ffprobeBinaryPromise) {
    ffprobeBinaryPromise = (async () => {
      try {
        execFileSync('ffprobe', ['-version'], { stdio: 'ignore' })
        return 'ffprobe'
      } catch {
        try {
          const module = await import('ffprobe-static')
          return module.default?.path ?? module.default
        } catch {
          return null
        }
      }
    })()
  }
  return ffprobeBinaryPromise
}

async function probe(file) {
  const binary = await resolveFfprobe()
  if (!binary) throw new Error('ffprobe unavailable; install ffprobe-static or system FFprobe before validating media')
  const output = execFileSync(binary, [
    '-v', 'error',
    '-show_entries', 'format=duration:stream=codec_name,width,height,r_frame_rate',
    '-of', 'json',
    file
  ], { encoding: 'utf8' })
  return JSON.parse(output)
}

export async function validateAsset(rootDir, asset) {
  const errors = []
  const absolute = path.join(rootDir, asset.relativePath)

  let info
  try {
    info = await stat(absolute)
  } catch {
    return [`missing file: ${asset.relativePath}`]
  }

  if (!info.isFile()) errors.push(`not a file: ${asset.relativePath}`)
  if (asset.maxBytes && info.size > asset.maxBytes) {
    errors.push(`byte budget exceeded: ${info.size} > ${asset.maxBytes}`)
  }

  const ext = extension(asset.relativePath)
  if (imageExtensions.has(ext)) {
    try {
      const metadata = await sharp(absolute).metadata()
      if (asset.width && metadata.width !== asset.width) {
        errors.push(`dimension width mismatch: ${metadata.width} != ${asset.width}`)
      }
      if (asset.height && metadata.height !== asset.height) {
        errors.push(`dimension height mismatch: ${metadata.height} != ${asset.height}`)
      }
      if (asset.assetType === 'animated-cover' && asset.durationSeconds && asset.fps) {
        const expectedFrames = Math.round(asset.durationSeconds * asset.fps)
        if (metadata.pages !== expectedFrames) {
          errors.push(`frame count mismatch: ${metadata.pages} != ${expectedFrames}`)
        }
        if (asset.variant === 'seamless-loop' && metadata.loop !== 0) {
          errors.push(`animation loop mismatch: ${metadata.loop} != 0`)
        }
      }
    } catch (error) {
      errors.push(`image decode failed: ${error.message}`)
    }
  }

  if (videoExtensions.has(ext) || audioExtensions.has(ext)) {
    try {
      const metadata = await probe(absolute)
      const stream = metadata.streams?.[0] ?? {}
      const duration = Number(metadata.format?.duration ?? 0)
      if (asset.width && stream.width !== asset.width) {
        errors.push(`video width mismatch: ${stream.width} != ${asset.width}`)
      }
      if (asset.height && stream.height !== asset.height) {
        errors.push(`video height mismatch: ${stream.height} != ${asset.height}`)
      }
      if (asset.durationSeconds && Math.abs(duration - asset.durationSeconds) > 0.25) {
        errors.push(`duration mismatch: ${duration} != ${asset.durationSeconds}`)
      }
      if (asset.codec && stream.codec_name !== asset.codec) {
        errors.push(`codec mismatch: ${stream.codec_name} != ${asset.codec}`)
      }
    } catch (error) {
      errors.push(`media probe failed: ${error.message}`)
    }
  }

  if (asset.sha256) {
    const buffer = await readFile(absolute)
    if (sha256(buffer) !== asset.sha256) {
      errors.push('sha256 mismatch')
    }
  }

  return errors
}

export async function validateManifest(rootDir, manifestPath) {
  const manifest = JSON.parse(await readFile(manifestPath, 'utf8'))
  const results = []
  for (const asset of manifest.assets) {
    const errors = await validateAsset(rootDir, asset)
    results.push({ assetId: asset.assetId, errors })
  }
  return {
    passed: results.filter((result) => result.errors.length === 0).length,
    failed: results.filter((result) => result.errors.length > 0).length,
    errors: results.filter((result) => result.errors.length > 0)
  }
}

async function main() {
  const args = process.argv.slice(2)
  const value = (flag, fallback) => {
    const index = args.indexOf(flag)
    return index >= 0 ? args[index + 1] : fallback
  }
  const rootDir = path.resolve(value('--root', 'assets'))
  const manifestPath = path.resolve(value('--manifest', 'assets/manifests/catalog.json'))
  const reportPath = path.resolve(value('--report', 'assets/manifests/validation-report.json'))
  const manifest = JSON.parse(await readFile(manifestPath, 'utf8'))
  const report = await validateManifest(rootDir, manifestPath)
  const statuses = new Map(report.errors.map((result) => [result.assetId, 'failed']))
  for (const asset of manifest.assets) asset.validationStatus = statuses.get(asset.assetId) ?? 'passed'
  await writeFile(manifestPath, JSON.stringify(manifest, null, 2))
  await mkdir(path.dirname(reportPath), { recursive: true })
  await writeFile(reportPath, JSON.stringify({ ...report, generatedAt: new Date().toISOString() }, null, 2))
  console.log(`passed=${report.passed} failed=${report.failed}`)
  if (report.failed > 0) process.exitCode = 1
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  await main()
}
