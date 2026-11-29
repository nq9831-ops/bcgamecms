import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'
import ffprobePath from 'ffprobe-static'
import { getSicboThreeSceneState, SICBO_THREE_DURATION_MS } from '../games/dice-sicbo/source/dice-sicbo-three-state.mjs'

test('starts and ends with the cup closed and dice concealed', () => {
  const start = getSicboThreeSceneState(0)
  const end = getSicboThreeSceneState(SICBO_THREE_DURATION_MS)
  assert.equal(start.cup.lift, 0)
  assert.ok(start.dice.every((die) => die.visibility === 0))
  assert.deepEqual(end, start)
})

test('shakes the cup with damped lateral motion', () => {
  const state = getSicboThreeSceneState(1000)
  assert.ok(Math.abs(state.cup.position[0]) > 0.05)
  assert.ok(Math.abs(state.cup.rotation[2]) > 0.001)
  assert.equal(getSicboThreeSceneState(0).cup.position[0], 0)
})

test('bounces dice above the table before they settle', () => {
  const falling = getSicboThreeSceneState(2250)
  const settled = getSicboThreeSceneState(2800)
  assert.ok(falling.dice.some((die) => die.position[1] > 1))
  assert.ok(settled.dice.every((die) => die.visibility === 1 && die.position[1] < 0.8))
})

test('lifts the cup clear of the revealed dice', () => {
  const state = getSicboThreeSceneState(2750)
  assert.equal(state.cup.lift, 1)
  assert.ok(state.cup.position[1] > 3)
  assert.equal(state.dice.length, 3)
})

test('encodes a short Three.js clip to H.264 and VP9 with fallback images', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'sicbo-three-video-'))
  const renderer = fileURLToPath(new URL('./render-three-dice-sicbo.mjs', import.meta.url))
  await promisify(execFile)(process.execPath, [renderer, '--duration', '500', '--fps', '4', '--width', '320', '--height', '180', '--out-dir', dir])
  for (const name of ['dice-sicbo_3d-demo_16x9_muted.mp4', 'dice-sicbo_3d-demo_16x9_muted.webm', 'dice-sicbo_3d-demo_poster_16x9.webp', 'dice-sicbo_3d-demo_mute_16x9.png', 'dice-sicbo_3d-demo_thumbnail_16x9.webp', 'dice-sicbo_3d-demo_render.json']) {
    assert.ok((await stat(path.join(dir, name))).isFile(), name)
  }
  const renderMetadata = JSON.parse(await readFile(path.join(dir, 'dice-sicbo_3d-demo_render.json'), 'utf8'))
  assert.equal(renderMetadata.webglVersion, 'WebGL2')
  assert.equal(renderMetadata.dieStats.torusCount, 0)
  assert.ok(renderMetadata.dieStats.circleCount >= 21)
  for (const [name, codec] of [['dice-sicbo_3d-demo_16x9_muted.mp4', 'h264'], ['dice-sicbo_3d-demo_16x9_muted.webm', 'vp9']]) {
    const { stdout } = await promisify(execFile)(ffprobePath.path, ['-v', 'error', '-show_entries', 'stream=codec_name,width,height:format=duration', '-of', 'json', path.join(dir, name)])
    const metadata = JSON.parse(stdout)
    assert.equal(metadata.streams[0].codec_name, codec)
    assert.equal(metadata.streams[0].width, 320)
    assert.equal(metadata.streams[0].height, 180)
    assert.ok(Math.abs(Number(metadata.format.duration) - 0.5) < 0.05)
  }
  await rm(dir, { recursive: true, force: true })
})
