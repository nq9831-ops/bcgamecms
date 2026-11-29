import { mkdir, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { execFile, spawn } from 'node:child_process'
import { promisify } from 'node:util'
import { once } from 'node:events'
import { createCanvas } from '@napi-rs/canvas'
import sharp from 'sharp'
import ffmpegPath from 'ffmpeg-static'
import { drawSicboFrame } from '../games/dice-sicbo/source/dice-sicbo-scene.mjs'

const execFileAsync = promisify(execFile)
const assetsRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')

export async function renderStill(timeMs, outputPath, width = 1280, height = 720) {
  const canvas = createCanvas(width, height)
  drawSicboFrame(canvas.getContext('2d'), timeMs, width, height)
  await mkdir(path.dirname(outputPath), { recursive: true })
  await writeFile(outputPath, canvas.toBuffer('image/png'))
}

export async function renderClip({ outDir, durationMs = 5000, fps = 24, width = 1280, height = 720 }) {
  if (!ffmpegPath) throw new Error('ffmpeg-static unavailable')
  await mkdir(outDir, { recursive: true })
  const frameCount = Math.max(1, Math.round((durationMs / 1000) * fps))
  const mp4 = path.join(outDir, 'dice-sicbo_canvas-demo_16x9_muted.mp4')
  const webm = path.join(outDir, 'dice-sicbo_canvas-demo_16x9_muted.webm')
  const poster = path.join(outDir, 'dice-sicbo_canvas-demo_poster_16x9.webp')
  const muteFrame = path.join(outDir, 'dice-sicbo_canvas-demo_mute_16x9.png')
  const thumbnail = path.join(outDir, 'dice-sicbo_canvas-demo_thumbnail_16x9.webp')
  const posterRaw = path.join(outDir, 'dice-sicbo_canvas-demo_poster_raw.png')
  const muteRaw = path.join(outDir, 'dice-sicbo_canvas-demo_mute_raw.png')
  const canvas = createCanvas(width, height)
  const context = canvas.getContext('2d')
  const encoder = spawn(ffmpegPath, [
    '-y', '-hide_banner', '-loglevel', 'error',
    '-f', 'rawvideo', '-pixel_format', 'rgba', '-video_size', `${width}x${height}`, '-framerate', String(fps), '-i', 'pipe:0',
    '-an', '-c:v', 'libx264', '-preset', 'fast', '-crf', '22', '-pix_fmt', 'yuv420p', '-movflags', '+faststart', mp4,
  ], { stdio: ['pipe', 'ignore', 'pipe'] })
  let stderr = ''
  encoder.stderr.on('data', (chunk) => { stderr += chunk.toString() })
  const completed = new Promise((resolve, reject) => {
    encoder.on('error', reject)
    encoder.on('close', (code) => code === 0 ? resolve() : reject(new Error(stderr || `ffmpeg exited ${code}`)))
  })
  try {
    for (let frame = 0; frame < frameCount; frame++) {
      drawSicboFrame(context, (frame / fps) * 1000, width, height)
      const pixels = Buffer.from(context.getImageData(0, 0, width, height).data)
      if (!encoder.stdin.write(pixels)) await once(encoder.stdin, 'drain')
    }
    encoder.stdin.end()
    await completed
    await execFileAsync(ffmpegPath, ['-y', '-hide_banner', '-loglevel', 'error', '-i', mp4, '-an', '-c:v', 'libvpx-vp9', '-b:v', '0', '-crf', '34', '-deadline', 'good', '-cpu-used', '4', '-row-mt', '1', '-pix_fmt', 'yuv420p', webm])
    await renderStill(Math.min(2750, durationMs / 2), posterRaw, width, height)
    await sharp(posterRaw).webp({ quality: 82, effort: 4 }).toFile(poster)
    await sharp(posterRaw).resize(Math.max(1, Math.round(width / 2)), Math.max(1, Math.round(height / 2)), { fit: 'cover' }).webp({ quality: 78, effort: 4 }).toFile(thumbnail)
    await execFileAsync(ffmpegPath, ['-y', '-hide_banner', '-loglevel', 'error', '-ss', '0.1', '-i', mp4, '-frames:v', '1', muteRaw])
    await sharp(muteRaw).png({ palette: true, colours: 128, quality: 75, compressionLevel: 9, effort: 10 }).toFile(muteFrame)
  } finally {
    await rm(posterRaw, { force: true })
    await rm(muteRaw, { force: true })
  }
  return { mp4, webm, poster, muteFrame, thumbnail, frameCount }
}

async function main() {
  const args = process.argv.slice(2)
  const value = (flag, fallback) => {
    const index = args.indexOf(flag)
    return index >= 0 ? Number(args[index + 1]) : fallback
  }
  if (args.includes('--still')) {
    const output = args[args.indexOf('--out') + 1]
    if (!output) throw new Error('--out is required with --still')
    await renderStill(value('--still', 0), path.resolve(output), value('--width', 1280), value('--height', 720))
    console.log(path.resolve(output))
    return
  }
  const outDir = path.resolve(args[args.indexOf('--out-dir') + 1] ?? path.join(assetsRoot, 'games/dice-sicbo/video'))
  const result = await renderClip({ outDir, durationMs: value('--duration', 5000), fps: value('--fps', 24), width: value('--width', 1280), height: value('--height', 720) })
  console.log(`canvas-demo frames=${result.frameCount} mp4=${result.mp4} webm=${result.webm}`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await main()
