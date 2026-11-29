import { createServer } from 'node:http'
import { mkdir, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import puppeteer from 'puppeteer'
import sharp from 'sharp'
import ffmpegPath from 'ffmpeg-static'

const execFileAsync = promisify(execFile)
const workspaceRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const assetsRoot = path.join(workspaceRoot, 'assets')
const mimeTypes = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.mjs': 'text/javascript; charset=utf-8', '.json': 'application/json; charset=utf-8', '.png': 'image/png', '.jpg': 'image/jpeg', '.webp': 'image/webp' }

async function startServer() {
  const server = createServer(async (request, response) => {
    try {
      const pathname = decodeURIComponent(new URL(request.url, 'http://127.0.0.1').pathname)
      if (pathname === '/favicon.ico') {
        response.writeHead(204)
        response.end()
        return
      }
      const file = path.resolve(workspaceRoot, `.${pathname}`)
      if (!file.startsWith(`${workspaceRoot}${path.sep}`)) throw new Error('invalid path')
      const body = await readFile(file)
      response.writeHead(200, { 'content-type': mimeTypes[path.extname(file)] ?? 'application/octet-stream', 'cache-control': 'no-store' })
      response.end(body)
    } catch {
      response.writeHead(404)
      response.end('not found')
    }
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  return { server, url: `http://127.0.0.1:${server.address().port}` }
}

export async function renderThreeClip({ outDir, durationMs = 5000, fps = 24, width = 1280, height = 720 }) {
  if (!ffmpegPath) throw new Error('ffmpeg-static unavailable')
  await mkdir(outDir, { recursive: true })
  const frameCount = Math.max(1, Math.round((durationMs / 1000) * fps))
  const frameDir = await mkdtemp(path.join(tmpdir(), 'sicbo-three-frames-'))
  const mp4 = path.join(outDir, 'dice-sicbo_3d-demo_16x9_muted.mp4')
  const webm = path.join(outDir, 'dice-sicbo_3d-demo_16x9_muted.webm')
  const poster = path.join(outDir, 'dice-sicbo_3d-demo_poster_16x9.webp')
  const muteFrame = path.join(outDir, 'dice-sicbo_3d-demo_mute_16x9.png')
  const thumbnail = path.join(outDir, 'dice-sicbo_3d-demo_thumbnail_16x9.webp')
  const metadataPath = path.join(outDir, 'dice-sicbo_3d-demo_render.json')
  const { server, url } = await startServer()
  let browser
  let webglVersion = 'unknown'
  let dieStats = []
  try {
    browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox', '--disable-dev-shm-usage', '--use-angle=swiftshader', '--enable-webgl', '--ignore-gpu-blocklist'] })
    const page = await browser.newPage()
    await page.setViewport({ width, height, deviceScaleFactor: 1 })
    const errors = []
    page.on('pageerror', (error) => errors.push(error.message))
    page.on('console', (message) => { if (message.type() === 'error') errors.push(message.text()) })
    await page.goto(`${url}/assets/games/dice-sicbo/source/dice-sicbo-three-demo.html?capture=1&width=${width}&height=${height}`, { waitUntil: 'networkidle0', timeout: 60000 })
    await page.waitForFunction('window.__SICBO_READY__ === true', { timeout: 60000 })
    webglVersion = await page.evaluate(() => window.__SICBO_WEBGL_VERSION__)
    dieStats = await page.evaluate(() => window.__SICBO_DIE_STATS__)
    for (let frame = 0; frame < frameCount; frame++) {
      await page.evaluate((time) => window.renderSicboFrame(time), (frame / fps) * 1000)
      await page.screenshot({ path: path.join(frameDir, `frame_${String(frame).padStart(4, '0')}.jpg`), type: 'jpeg', quality: 96 })
    }
    if (errors.length) throw new Error(errors.join('\n'))
  } finally {
    if (browser) await browser.close()
    await new Promise((resolve) => server.close(resolve))
  }
  try {
    await execFileAsync(ffmpegPath, ['-y', '-hide_banner', '-loglevel', 'error', '-framerate', String(fps), '-i', path.join(frameDir, 'frame_%04d.jpg'), '-frames:v', String(frameCount), '-an', '-c:v', 'libx264', '-preset', 'fast', '-crf', '20', '-pix_fmt', 'yuv420p', '-movflags', '+faststart', mp4])
    await execFileAsync(ffmpegPath, ['-y', '-hide_banner', '-loglevel', 'error', '-i', mp4, '-an', '-c:v', 'libvpx-vp9', '-b:v', '0', '-crf', '32', '-deadline', 'good', '-cpu-used', '4', '-row-mt', '1', '-pix_fmt', 'yuv420p', webm])
    const posterIndex = Math.min(frameCount - 1, Math.round((Math.min(2750, durationMs / 2) / 1000) * fps))
    const posterFrame = path.join(frameDir, `frame_${String(posterIndex).padStart(4, '0')}.jpg`)
    await sharp(posterFrame).webp({ quality: 86, effort: 4 }).toFile(poster)
    await sharp(posterFrame).resize(Math.max(1, Math.round(width / 2)), Math.max(1, Math.round(height / 2)), { fit: 'cover' }).webp({ quality: 80, effort: 4 }).toFile(thumbnail)
    await sharp(path.join(frameDir, 'frame_0000.jpg')).png({ palette: true, colours: 128, quality: 78, compressionLevel: 9, effort: 10 }).toFile(muteFrame)
    await writeFile(metadataPath, JSON.stringify({
      schemaVersion: '1.0.0',
      generatedAt: new Date().toISOString(),
      webglVersion,
      width,
      height,
      fps,
      durationSeconds: durationMs / 1000,
      frameCount,
      dieStats: {
        torusCount: dieStats.reduce((sum, die) => sum + die.torusCount, 0),
        circleCount: dieStats.reduce((sum, die) => sum + die.circleCount, 0),
      },
    }, null, 2))
  } finally {
    await rm(frameDir, { recursive: true, force: true })
  }
  return { mp4, webm, poster, muteFrame, thumbnail, frameCount, webglVersion }
}

async function main() {
  const args = process.argv.slice(2)
  const value = (flag, fallback) => {
    const index = args.indexOf(flag)
    return index >= 0 ? Number(args[index + 1]) : fallback
  }
  const outDir = path.resolve(args[args.indexOf('--out-dir') + 1] ?? path.join(assetsRoot, 'games/dice-sicbo/video'))
  const result = await renderThreeClip({ outDir, durationMs: value('--duration', 5000), fps: value('--fps', 24), width: value('--width', 1280), height: value('--height', 720) })
  console.log(`three-demo frames=${result.frameCount} webgl=${result.webglVersion} mp4=${result.mp4} webm=${result.webm}`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await main()
