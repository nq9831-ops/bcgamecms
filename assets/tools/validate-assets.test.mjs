import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import sharp from 'sharp'
import { validateAsset } from './validate-assets.mjs'

async function fixture() {
  const dir = await mkdtemp(path.join(tmpdir(), 'asset-validator-'))
  const file = path.join(dir, 'cover.png')
  await sharp({ create: { width: 32, height: 18, channels: 3, background: '#000000' } })
    .png()
    .toFile(file)
  return { dir, file }
}

test('accepts a valid image within byte budget', async () => {
  const { dir } = await fixture()
  const errors = await validateAsset(dir, {
    assetId: 'test-cover',
    relativePath: 'cover.png',
    assetType: 'image',
    width: 32,
    height: 18,
    maxBytes: 100000
  })
  assert.deepEqual(errors, [])
  await rm(dir, { recursive: true, force: true })
})

test('rejects a missing file', async () => {
  const { dir } = await fixture()
  const errors = await validateAsset(dir, {
    assetId: 'missing',
    relativePath: 'missing.png',
    assetType: 'image'
  })
  assert.ok(errors.some((error) => error.includes('missing')))
  await rm(dir, { recursive: true, force: true })
})

test('rejects an image over its byte budget', async () => {
  const { dir } = await fixture()
  const errors = await validateAsset(dir, {
    assetId: 'oversize',
    relativePath: 'cover.png',
    assetType: 'image',
    maxBytes: 1
  })
  assert.ok(errors.some((error) => error.includes('byte budget')))
  await rm(dir, { recursive: true, force: true })
})

test('rejects incorrect image dimensions', async () => {
  const { dir } = await fixture()
  const errors = await validateAsset(dir, {
    assetId: 'wrong-size',
    relativePath: 'cover.png',
    assetType: 'image',
    width: 64,
    height: 64
  })
  assert.ok(errors.some((error) => error.includes('dimension')))
  await rm(dir, { recursive: true, force: true })
})

test('accepts a valid WAV master with media metadata', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'asset-validator-audio-'))
  const sampleRate = 48000
  const samples = sampleRate / 10
  const wav = Buffer.alloc(44 + samples * 2)
  wav.write('RIFF', 0)
  wav.writeUInt32LE(36 + samples * 2, 4)
  wav.write('WAVE', 8)
  wav.write('fmt ', 12)
  wav.writeUInt32LE(16, 16)
  wav.writeUInt16LE(1, 20)
  wav.writeUInt16LE(1, 22)
  wav.writeUInt32LE(sampleRate, 24)
  wav.writeUInt32LE(sampleRate * 2, 28)
  wav.writeUInt16LE(2, 32)
  wav.writeUInt16LE(16, 34)
  wav.write('data', 36)
  wav.writeUInt32LE(samples * 2, 40)
  await writeFile(path.join(dir, 'sound.wav'), wav)
  const errors = await validateAsset(dir, {
    assetId: 'test-audio',
    relativePath: 'sound.wav',
    assetType: 'audio-master',
    durationSeconds: 0.1,
    codec: 'pcm_s16le'
  })
  assert.deepEqual(errors, [])
  await rm(dir, { recursive: true, force: true })
})

test('rejects an animated WebP with an incorrect frame count', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'asset-validator-motion-'))
  const frames = Buffer.alloc(32 * 18 * 2 * 3)
  await sharp(frames, { raw: { width: 32, height: 36, channels: 3 } })
    .webp({ pageHeight: 18, delay: [100, 100], loop: 0 })
    .toFile(path.join(dir, 'motion.webp'))
  const errors = await validateAsset(dir, {
    assetId: 'test-motion',
    relativePath: 'motion.webp',
    assetType: 'animated-cover',
    width: 32,
    height: 18,
    durationSeconds: 0.3,
    fps: 10,
    variant: 'seamless-loop'
  })
  assert.ok(errors.some((error) => error.includes('frame count')))
  await rm(dir, { recursive: true, force: true })
})
