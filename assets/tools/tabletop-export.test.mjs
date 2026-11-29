import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

test('exports a showcase board plus transparent PNG and GLB for each selected asset', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'tabletop-assets-'))
  const renderer = fileURLToPath(new URL('./render-tabletop-assets.mjs', import.meta.url))
  await promisify(execFile)(process.execPath, [renderer, '--asset-limit', '2', '--board-width', '640', '--board-height', '360', '--asset-size', '128', '--out-dir', dir])
  const board = await sharp(path.join(dir, 'board.png')).metadata()
  assert.equal(board.width, 640)
  assert.equal(board.height, 360)
  assert.ok((await stat(path.join(dir, 'board.webp'))).isFile())
  const manifest = JSON.parse(await readFile(path.join(dir, 'manifest.json'), 'utf8'))
  assert.equal(manifest.assets.length, 2)
  for (const id of ['dice-cup', 'dice-ivory']) {
    const png = await sharp(path.join(dir, 'assets/props', `${id}.png`)).metadata()
    assert.equal(png.width, 128)
    assert.equal(png.height, 128)
    assert.equal(png.hasAlpha, true)
    const pixels = await sharp(path.join(dir, 'assets/props', `${id}.png`)).ensureAlpha().raw().toBuffer()
    let visiblePixels = 0
    for (let index = 3; index < pixels.length; index += 4) if (pixels[index] > 0) visiblePixels++
    assert.ok(visiblePixels > 100, `${id} visible pixels=${visiblePixels}`)
    const glb = await readFile(path.join(dir, 'assets/props', `${id}.glb`))
    assert.equal(glb.subarray(0, 4).toString(), 'glTF')
  }
  await rm(dir, { recursive: true, force: true })
})
