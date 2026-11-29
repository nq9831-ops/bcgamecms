import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { ChromePage } from './chrome.mjs'

const APP_ROOT = fileURLToPath(new URL('../', import.meta.url))
let server
let origin
let chrome

before(async () => {
  server = await createServer({
    root: APP_ROOT,
    logLevel: 'error',
    server: { host: '127.0.0.1', port: 0 },
  })
  await server.listen()
  origin = `http://127.0.0.1:${server.httpServer.address().port}`
  chrome = await ChromePage.launch()
})

after(async () => {
  await chrome?.close()
  await server?.close()
})

async function openLobbyWithBetSlip(width, height) {
  const { page } = chrome
  await page.setViewport(width, height)
  await page.navigate(`${origin}/table/baccarat-01`)
  await page.waitFor('document.querySelector("button[aria-pressed]") != null', 'table markets')

  const tableColumns = await page.evaluate(`
    (() => {
      const root = document.querySelector('h1').parentElement
      const grid = root.lastElementChild
      return getComputedStyle(grid).gridTemplateColumns.split(' ').length
    })()
  `)

  await page.navigate(`${origin}/`)
  await page.waitFor('document.querySelector("h1") != null', 'lobby content')
  await page.waitFor(`
    document.querySelector('h1').closest('section').children[1]
      .firstElementChild.children[1].querySelectorAll('a').length > 0
  `, 'loaded game grid')
  await page.evaluate(`
    (async () => {
      const { useBetSlip } = await import('/src/features/betslip/store.ts')
      useBetSlip.getState().add({
        id: 'baccarat-01:banker',
        market: 'banker',
        odds: '1.95',
        stakeMinor: 1000,
        tableId: 'baccarat-01',
        tableName: 'Layout test table',
        roundId: 'layout-test',
        currency: 'CNY',
        limitMaxMinor: 5000000,
      })
    })()
  `)
  await page.waitFor('document.querySelector("[aria-haspopup=dialog]") != null', 'persistent bet slip dock')

  return page.evaluate(`
    (() => {
      const layout = document.querySelector('#root > div')
      const lobby = document.querySelector('h1').closest('section')
      const hero = lobby.firstElementChild
      const lower = lobby.children[1]
      const games = lower.firstElementChild.children[1].firstElementChild
      const dock = document.querySelector('[aria-haspopup=dialog]').parentElement
      const nav = document.querySelector('nav')
      const rect = (element) => {
        const value = element.getBoundingClientRect()
        return { top: value.top, right: value.right, bottom: value.bottom, left: value.left }
      }
      return {
        mode: layout.dataset.layout,
        orientation: layout.dataset.orientation,
        heroColumns: getComputedStyle(hero).gridTemplateColumns.split(' ').length,
        gameColumns: getComputedStyle(games).gridTemplateColumns.split(' ').length,
        dock: rect(dock),
        nav: rect(nav),
        overflow: document.documentElement.scrollWidth - window.innerWidth,
      }
    })()
  `).then((layout) => ({ ...layout, tableColumns }))
}

function assertDockDoesNotOverlapNavigation(layout) {
  assert.ok(
    layout.dock.bottom <= layout.nav.top + 0.5,
    `bet slip overlaps bottom navigation: dock bottom ${layout.dock.bottom}, nav top ${layout.nav.top}`,
  )
}

test('844×390 keeps phone grids and the bet slip above bottom navigation', async () => {
  const layout = await openLobbyWithBetSlip(844, 390)
  assert.equal(layout.mode, 'phone')
  assert.equal(layout.orientation, 'compact-landscape')
  assert.equal(layout.heroColumns, 1)
  assert.equal(layout.gameColumns, 2)
  assert.equal(layout.tableColumns, 1)
  assertDockDoesNotOverlapNavigation(layout)
  assert.ok(layout.overflow <= 0)
})

test('1024×768 keeps tablet grids and the bet slip above bottom navigation', async () => {
  const layout = await openLobbyWithBetSlip(1024, 768)
  assert.equal(layout.mode, 'tablet')
  assertDockDoesNotOverlapNavigation(layout)
  assert.equal(layout.heroColumns, 2)
  assert.equal(layout.gameColumns, 3)
  assert.equal(layout.tableColumns, 2)
  assert.ok(layout.overflow <= 0)
})

test('1199×900 keeps tablet grids and the bet slip above bottom navigation', async () => {
  const layout = await openLobbyWithBetSlip(1199, 900)
  assert.equal(layout.mode, 'tablet')
  assertDockDoesNotOverlapNavigation(layout)
  assert.equal(layout.heroColumns, 2)
  assert.equal(layout.gameColumns, 3)
  assert.equal(layout.tableColumns, 2)
  assert.ok(layout.overflow <= 0)
})
