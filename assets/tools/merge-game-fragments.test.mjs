import test from 'node:test'
import assert from 'node:assert/strict'
import { mergeAssets } from './merge-game-fragments.mjs'

test('preserves catalog assets and appends new fragment assets', () => {
  const ui = { assetId: 'ui.icon.home', bytes: 10 }
  const game = { assetId: 'game.cover.webp', bytes: 20 }
  const result = mergeAssets([ui], [game])
  assert.deepEqual(result.assets, [ui, game])
  assert.equal(result.replaced, 0)
  assert.equal(result.added, 1)
})

test('replaces matching assets without duplication on repeated merges', () => {
  const previous = { assetId: 'game.cover.webp', bytes: 20 }
  const next = { assetId: 'game.cover.webp', bytes: 30 }
  const result = mergeAssets([previous], [next])
  assert.deepEqual(result.assets, [next])
  assert.equal(result.replaced, 1)
  assert.equal(result.added, 0)
})

test('rejects conflicting entries for the same asset id', () => {
  assert.throws(() => mergeAssets([], [
    { assetId: 'game.video.mp4', bytes: 20 },
    { assetId: 'game.video.mp4', bytes: 30 },
  ]), /conflicting fragment entries/)
})
