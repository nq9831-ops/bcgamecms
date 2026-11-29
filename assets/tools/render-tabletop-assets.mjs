import { createServer } from 'node:http'
import { mkdir, readFile, rm, stat, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import puppeteer from 'puppeteer'
import sharp from 'sharp'

const workspaceRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const assetsRoot = path.join(workspaceRoot, 'assets')
const mimeTypes = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.mjs': 'text/javascript; charset=utf-8', '.json': 'application/json; charset=utf-8', '.png': 'image/png', '.webp': 'image/webp' }

async function startServer() {
  const server = createServer(async (request, response) => {
    try {
      const pathname = decodeURIComponent(new URL(request.url, 'http://127.0.0.1').pathname)
      if (pathname === '/favicon.ico') { response.writeHead(204); response.end(); return }
      const file = path.resolve(workspaceRoot, `.${pathname}`)
      if (!file.startsWith(`${workspaceRoot}${path.sep}`)) throw new Error('invalid path')
      const body = await readFile(file)
      response.writeHead(200, { 'content-type': mimeTypes[path.extname(file)] ?? 'application/octet-stream', 'cache-control': 'no-store' })
      response.end(body)
    } catch {
      response.writeHead(404); response.end('not found')
    }
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  return { server, url: `http://127.0.0.1:${server.address().port}` }
}

async function digest(file) {
  return createHash('sha256').update(await readFile(file)).digest('hex')
}

export async function renderTabletopAssets({ outDir, assetLimit = 64, boardWidth = 3840, boardHeight = 2160, assetSize = 1024 }) {
  await mkdir(outDir, { recursive: true })
  const { server, url } = await startServer()
  let browser
  const errors = []
  try {
    browser = await puppeteer.launch({ headless: true, args: ['--no-sandbox', '--disable-dev-shm-usage', '--use-angle=swiftshader', '--enable-webgl', '--ignore-gpu-blocklist'] })
    const page = await browser.newPage()
    await page.setViewport({ width: boardWidth, height: boardHeight, deviceScaleFactor: 1 })
    page.on('pageerror', (error) => errors.push(error.message))
    page.on('console', (message) => { if (message.type() === 'error') errors.push(message.text()) })
    await page.goto(`${url}/assets/games/dice-sicbo/source/tabletop-asset-showcase.html?capture=1&width=${boardWidth}&height=${boardHeight}`, { waitUntil: 'networkidle0', timeout: 120000 })
    await page.waitForFunction('window.__TABLETOP_READY__ === true', { timeout: 120000 })
    const webglVersion = await page.evaluate(() => window.__TABLETOP_WEBGL_VERSION__)
    const definitions = await page.evaluate(() => [...window.__TABLETOP_API__.assets.values()].map((object) => object.userData.definition))
    const selected = definitions.slice(0, Math.max(1, Math.min(assetLimit, definitions.length)))
    const boardPng = path.join(outDir, 'board.png')
    const boardWebp = path.join(outDir, 'board.webp')
    await page.screenshot({ path: boardPng, type: 'png' })
    await sharp(boardPng).webp({ quality: 92, effort: 4 }).toFile(boardWebp)
    await page.setViewport({ width: assetSize, height: assetSize, deviceScaleFactor: 1 })
    await page.evaluate((size) => window.__TABLETOP_API__.resize(size, size), assetSize)
    const records = []
    for (const definition of selected) {
      await page.evaluate((id) => window.__TABLETOP_API__.renderAsset(id), definition.id)
      const directory = path.join(outDir, 'assets', definition.category)
      await mkdir(directory, { recursive: true })
      const png = path.join(directory, `${definition.id}.png`)
      const glb = path.join(directory, `${definition.id}.glb`)
      const canvas = await page.$('#scene')
      await canvas.screenshot({ path: png, type: 'png', omitBackground: true })
      const base64 = await page.evaluate(async (id) => {
        const buffer = await window.__TABLETOP_API__.exportAssetGlb(id)
        const bytes = new Uint8Array(buffer)
        let binary = ''
        for (let offset = 0; offset < bytes.length; offset += 32768) binary += String.fromCharCode(...bytes.subarray(offset, offset + 32768))
        return btoa(binary)
      }, definition.id)
      await writeFile(glb, Buffer.from(base64, 'base64'))
      records.push({
        id: definition.id,
        category: definition.category,
        kind: definition.kind,
        variant: definition.variant,
        png: path.relative(outDir, png),
        glb: path.relative(outDir, glb),
        pngBytes: (await stat(png)).size,
        glbBytes: (await stat(glb)).size,
        pngSha256: await digest(png),
        glbSha256: await digest(glb),
      })
    }
    if (errors.length) throw new Error(errors.join('\n'))
    const manifest = {
      schemaVersion: '1.0.0',
      generatedAt: new Date().toISOString(),
      status: 'ready',
      webglVersion,
      board: { png: 'board.png', webp: 'board.webp', width: boardWidth, height: boardHeight, pngSha256: await digest(boardPng), webpSha256: await digest(boardWebp) },
      assetCount: records.length,
      assets: records,
    }
    const manifestPath = path.join(outDir, 'manifest.json')
    await writeFile(manifestPath, JSON.stringify(manifest, null, 2))
    const sums = [boardPng, boardWebp, manifestPath, ...records.flatMap((record) => [path.join(outDir, record.png), path.join(outDir, record.glb)])]
    await writeFile(path.join(outDir, 'SHA256SUMS'), (await Promise.all(sums.map(async (file) => `${await digest(file)}  ${path.relative(outDir, file)}`))).join('\n') + '\n')
    return { ...manifest, outDir }
  } finally {
    if (browser) await browser.close()
    await new Promise((resolve) => server.close(resolve))
  }
}

async function main() {
  const args = process.argv.slice(2)
  const value = (flag, fallback) => {
    const index = args.indexOf(flag)
    return index >= 0 ? Number(args[index + 1]) : fallback
  }
  const outDir = path.resolve(args[args.indexOf('--out-dir') + 1] ?? path.join(assetsRoot, 'games/dice-sicbo/exports/tabletop'))
  const result = await renderTabletopAssets({ outDir, assetLimit: value('--asset-limit', 64), boardWidth: value('--board-width', 3840), boardHeight: value('--board-height', 2160), assetSize: value('--asset-size', 1024) })
  console.log(`tabletop-assets=${result.assetCount} webgl=${result.webglVersion} board=${result.board.width}x${result.board.height} out=${result.outDir}`)
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await main()
