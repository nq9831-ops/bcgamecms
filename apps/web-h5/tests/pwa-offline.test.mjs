import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { preview } from 'vite'
import { ChromePage } from './chrome.mjs'

const APP_ROOT = fileURLToPath(new URL('../', import.meta.url))
let server
let origin
let chrome

before(async () => {
  server = await preview({
    root: APP_ROOT,
    logLevel: 'error',
    preview: { host: '127.0.0.1', port: 0 },
  })
  origin = `http://127.0.0.1:${server.httpServer.address().port}`
  chrome = await ChromePage.launch()
})

after(async () => {
  await chrome?.close()
  await new Promise((resolve) => server?.httpServer.close(resolve))
})

test('a fresh profile works offline immediately after its first production load', async () => {
  const { page } = chrome
  await page.setViewport(390, 844)
  await page.navigate(origin)
  await page.waitFor('document.querySelector("h1") != null', 'online lobby')
  await page.waitFor('navigator.serviceWorker.controller != null', 'service worker control')

  const manifest = await page.evaluate(`
    fetch('/precache-manifest.json', { cache: 'no-store' }).then((response) => response.json())
  `)
  assert.ok(manifest.precache.some((path) => /^\/assets\/.*\.js$/.test(path)))
  assert.ok(manifest.precache.some((path) => /^\/assets\/.*\.css$/.test(path)))

  const cachedPaths = await page.evaluate(`
    (async () => {
      const cache = await caches.open(${JSON.stringify(manifest.cacheName)})
      return (await cache.keys()).map((request) => new URL(request.url).pathname).sort()
    })()
  `)
  assert.deepEqual(cachedPaths, [...manifest.precache].sort())

  await page.setOffline(true)
  await page.navigate(`${origin}/`)
  await page.waitFor('document.querySelector("#root").children.length > 0 && document.querySelector("h1") != null', 'offline app render')

  const offlineState = await page.evaluate(`({
    online: navigator.onLine,
    heading: document.querySelector('h1')?.textContent,
    scripts: document.querySelectorAll('script[type="module"]').length,
    stylesheets: document.styleSheets.length,
    navigation: document.querySelector('nav') != null,
  })`)
  assert.equal(offlineState.online, false)
  assert.equal(offlineState.heading, '游戏大厅')
  assert.ok(offlineState.scripts > 0)
  assert.ok(offlineState.stylesheets > 0)
  assert.equal(offlineState.navigation, true)
})
