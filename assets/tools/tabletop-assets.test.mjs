import test from 'node:test'
import assert from 'node:assert/strict'
import { TABLE_TOP_ASSETS, getTabletopBoardLayout } from '../games/dice-sicbo/source/tabletop-asset-registry.mjs'

test('registers exactly 64 unique core tabletop assets', () => {
  assert.equal(TABLE_TOP_ASSETS.length, 64)
  assert.equal(new Set(TABLE_TOP_ASSETS.map((asset) => asset.id)).size, 64)
})

test('keeps the approved category counts', () => {
  const counts = TABLE_TOP_ASSETS.reduce((result, asset) => {
    result[asset.category] = (result[asset.category] ?? 0) + 1
    return result
  }, {})
  assert.deepEqual(counts, { props: 18, ui: 32, interface: 14 })
})

test('reserves a central hero stage and 60 non-overlapping grid cells', () => {
  const layout = getTabletopBoardLayout()
  assert.deepEqual(layout.heroIds, ['dice-cup', 'dice-ivory', 'dice-onyx', 'dice-jade'])
  assert.equal(layout.cells.length, 60)
  assert.equal(new Set(layout.cells.map((cell) => `${cell.col}:${cell.row}`)).size, 60)
  assert.ok(layout.cells.every((cell) => !(cell.col >= 4 && cell.col <= 7 && cell.row >= 1 && cell.row <= 3)))
})
