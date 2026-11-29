import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, rm, stat } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'
import ffprobePath from 'ffprobe-static'
import sharp from 'sharp'
import { createCanvas } from '@napi-rs/canvas'
import { renderStill } from './render-canvas-dice-sicbo.mjs'
import { drawSicboFrame, getSicboSceneState, SICBO_DURATION_MS } from '../games/dice-sicbo/source/dice-sicbo-scene.mjs'

test('starts and ends with the cup closed and dice concealed', () => {
  const start = getSicboSceneState(0)
  const end = getSicboSceneState(SICBO_DURATION_MS)
  assert.equal(start.cupLift, 0)
  assert.equal(start.diceVisibility, 0)
  assert.deepEqual(end, start)
})

test('reveals the dice during the middle of the loop', () => {
  const state = getSicboSceneState(2750)
  assert.equal(state.cupLift, 1)
  assert.equal(state.diceVisibility, 1)
  assert.equal(state.dice.length, 3)
})

test('wraps time so matching loop phases produce identical state', () => {
  assert.deepEqual(getSicboSceneState(2500), getSicboSceneState(7500))
})

test('renders identical pixels at the loop boundary', () => {
  const canvas = createCanvas(1280, 720)
  const context = canvas.getContext('2d')
  drawSicboFrame(context, 0)
  const first = Buffer.from(context.getImageData(0, 0, 1280, 720).data)
  drawSicboFrame(context, SICBO_DURATION_MS)
  const last = Buffer.from(context.getImageData(0, 0, 1280, 720).data)
  assert.deepEqual(last, first)
})

test('renders a non-empty reveal frame that differs from the closed frame', () => {
  const canvas = createCanvas(1280, 720)
  const context = canvas.getContext('2d')
  drawSicboFrame(context, 0)
  const closed = Buffer.from(context.getImageData(0, 0, 1280, 720).data)
  drawSicboFrame(context, 2750)
  const reveal = Buffer.from(context.getImageData(0, 0, 1280, 720).data)
  assert.notDeepEqual(reveal, closed)
  assert.ok(reveal.some((value, index) => index % 4 === 3 && value === 255))
})

test('orients the dice cup with a metal crown and a dark downward opening', () => {
  const canvas = createCanvas(1280, 720)
  const context = canvas.getContext('2d')
  drawSicboFrame(context, 0)
  const crown = context.getImageData(640, 250, 1, 1).data
  const mouth = context.getImageData(640, 450, 1, 1).data
  assert.ok(crown[0] > 120 && crown[1] > 80 && crown[2] < 120, `crown=${[...crown]}`)
  assert.ok(mouth[0] + mouth[1] + mouth[2] < 240, `mouth=${[...mouth]}`)
})

test('exports a still frame at the requested dimensions', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'sicbo-canvas-still-'))
  const output = path.join(dir, 'reveal.png')
  await renderStill(2750, output, 320, 180)
  const metadata = await sharp(output).metadata()
  assert.equal(metadata.format, 'png')
  assert.equal(metadata.width, 320)
  assert.equal(metadata.height, 180)
  await rm(dir, { recursive: true, force: true })
})

test('encodes a short Canvas clip to H.264 and VP9 with fallback images', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'sicbo-canvas-video-'))
  const renderer = fileURLToPath(new URL('./render-canvas-dice-sicbo.mjs', import.meta.url))
  await promisify(execFile)(process.execPath, [renderer, '--duration', '500', '--fps', '4', '--width', '320', '--height', '180', '--out-dir', dir])
  for (const name of ['dice-sicbo_canvas-demo_16x9_muted.mp4', 'dice-sicbo_canvas-demo_16x9_muted.webm', 'dice-sicbo_canvas-demo_poster_16x9.webp', 'dice-sicbo_canvas-demo_mute_16x9.png', 'dice-sicbo_canvas-demo_thumbnail_16x9.webp']) {
    assert.ok((await stat(path.join(dir, name))).isFile(), name)
  }
  for (const [name, codec] of [['dice-sicbo_canvas-demo_16x9_muted.mp4', 'h264'], ['dice-sicbo_canvas-demo_16x9_muted.webm', 'vp9']]) {
    const { stdout } = await promisify(execFile)(ffprobePath.path, ['-v', 'error', '-show_entries', 'stream=codec_name,width,height:format=duration', '-of', 'json', path.join(dir, name)])
    const metadata = JSON.parse(stdout)
    assert.equal(metadata.streams[0].codec_name, codec)
    assert.equal(metadata.streams[0].width, 320)
    assert.equal(metadata.streams[0].height, 180)
    assert.ok(Math.abs(Number(metadata.format.duration) - 0.5) < 0.05)
  }
  await rm(dir, { recursive: true, force: true })
})
