import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, rm } from 'node:fs/promises'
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
