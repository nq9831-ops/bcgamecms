import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { preview } from 'vite'
import { ChromePage } from './chrome.mjs'

const H5_ROOT = fileURLToPath(new URL('../', import.meta.url))
const ADMIN_ROOT = fileURLToPath(new URL('../../web-admin/', import.meta.url))
let adminServer
let h5Server
let adminOrigin
let h5Origin
let chrome

before(async () => {
  adminServer = await createServer({
    root: ADMIN_ROOT,
    logLevel: 'error',
    server: { host: '127.0.0.1', port: 0 },
  })
  await adminServer.listen()
  adminOrigin = `http://127.0.0.1:${adminServer.httpServer.address().port}`

  h5Server = await preview({
    root: H5_ROOT,
    logLevel: 'error',
    preview: { host: '127.0.0.1', port: 0 },
  })
  h5Origin = `http://127.0.0.1:${h5Server.httpServer.address().port}`
  chrome = await ChromePage.launch()
  await chrome.page.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `
      try {
        localStorage.setItem('bc.theme', 'light')
        sessionStorage.setItem('bcgame.access_token', 'quality-audit')
      } catch {}
    `,
  })
})

after(async () => {
  await chrome?.close()
  await adminServer?.close()
  await h5Server?.close()
})

async function sendKey(key, code, virtualKeyCode, modifiers = 0) {
  await chrome.page.send('Input.dispatchKeyEvent', { type: 'keyDown', key, code, windowsVirtualKeyCode: virtualKeyCode, modifiers })
  await chrome.page.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: virtualKeyCode, modifiers })
}

test('H5 Chrome：浅色 AA、分类/summary 错误重试、搜索防抖', async () => {
  const { page } = chrome
  await page.setViewport(390, 844)
  await page.navigate(`${h5Origin}/`)
  await page.waitFor('document.querySelector("h1") != null', 'lobby render')
  await page.evaluate(`document.documentElement.dataset.theme = 'light'`)
  await page.waitFor('document.documentElement.dataset.theme === "light"', 'light theme')
  await page.waitFor('document.querySelector("[role=alert]")?.textContent.includes("加载失败，请重试")', 'category error state')

  const categoryError = await page.evaluate(`(() => {
    const alert = document.querySelector("[role=alert]")
    return { text: alert?.textContent, retry: alert?.querySelector("button")?.textContent }
  })()`)
  assert.match(categoryError.text, /加载失败，请重试/)
  assert.equal(categoryError.retry, '重试')

  const contrast = await page.evaluate(`(() => {
    const parse = (value) => value.match(/[\\d.]+/g).slice(0, 3).map(Number)
    const luminance = (rgb) => rgb.map((channel) => {
      const value = channel / 255
      return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
    }).reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0)
    const ratio = (a, b) => {
      const x = luminance(parse(a))
      const y = luminance(parse(b))
      return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05)
    }
    const host = document.createElement('div')
    host.className = 'bg-surface'
    host.style.cssText = 'position:absolute;left:-9999px;top:0'
    document.body.append(host)
    const names = ['ink', 'ink-2', 'ink-3', 'accent-text', 'success-text', 'warning-text', 'danger-text', 'info-text']
    const result = {}
    for (const name of names) {
      const child = document.createElement('span')
      child.className = 'text-' + name
      child.textContent = name
      host.append(child)
      const style = getComputedStyle(child)
      result[name] = { color: style.color, ratio: ratio(style.color, getComputedStyle(host).backgroundColor) }
    }
    host.remove()
    return result
  })()`)
  for (const [name, value] of Object.entries(contrast)) {
    assert.ok(value.ratio >= 4.5, `${name} contrast ${value.ratio}`)
  }

  await page.navigate(`${h5Origin}/wallet`)
  await page.evaluate(`sessionStorage.setItem('bcgame.access_token', 'quality-audit')`)
  await page.navigate(`${h5Origin}/wallet`)
  await page.waitFor('document.querySelector("[aria-live=assertive] [role=alert]") != null', 'wallet summary error state')
  const walletError = await page.evaluate(`(() => {
    const alert = document.querySelector("[aria-live=assertive] [role=alert]")
    return { text: alert?.textContent, retry: alert?.querySelector("button")?.textContent }
  })()`)
  assert.match(walletError.text, /加载失败，请重试/)
  assert.equal(walletError.retry, '重试')

  await page.navigate(`${h5Origin}/search`)
  await page.waitFor('document.querySelector("input[type=search]") != null', 'search page')
  const immediate = await page.evaluate(`(() => {
    const input = document.querySelector("input[type=search]")
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(input, '百家乐')
    input.dispatchEvent(new Event('input', { bubbles: true }))
    return input.value
  })()`)
  assert.equal(immediate, '百家乐')
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 120)))
  const earlyRequests = await page.evaluate(`performance.getEntriesByType('resource').filter((entry) => entry.name.includes('/v1/games?search=')).length`)
  assert.equal(earlyRequests, 0)
  await page.waitFor(`performance.getEntriesByType('resource').some((entry) => entry.name.includes('/v1/games?search='))`, 'debounced search request')
})

test('Admin Chrome：焦点陷阱、Esc/还原、inert、reduced-motion、lazy chunk', async () => {
  const { page } = chrome
  await page.setViewport(1280, 900)
  await page.navigate(`${adminOrigin}/login`)
  await page.waitFor('document.querySelector("input") != null', 'admin login')
  await page.evaluate(`(() => {
    const input = document.querySelector("input")
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(input, 'test-token')
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })()`)
  await page.waitFor('document.querySelector("input").value === "test-token"', 'admin token input')
  await page.evaluate(`document.querySelector("form button").click()`)
  await page.waitFor('document.querySelector("h1")?.textContent === "运营总览"', 'admin dashboard')

  await page.navigate(`${adminOrigin}/withdrawals`)
  await page.waitFor('Array.from(document.querySelectorAll("button")).some((button) => button.textContent === "审批通过")', 'withdrawal queue')
  const lazyLoaded = await page.evaluate(`performance.getEntriesByType('resource').some((entry) => entry.name.includes('/src/pages/WithdrawalsPage.tsx'))`)
  assert.equal(lazyLoaded, true)

  await page.evaluate(`(() => {
    const trigger = Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "审批通过")
    trigger.focus()
    trigger.click()
  })()`)
  await page.waitFor('document.querySelector("[role=dialog]") != null', 'confirmation dialog')
  const opened = await page.evaluate(`(() => {
    const root = document.getElementById('root')
    return {
      inert: root.inert,
      ariaHidden: root.getAttribute('aria-hidden'),
      focus: document.activeElement?.textContent,
      topElement: document.elementFromPoint(20, 20)?.className,
    }
  })()`)
  assert.equal(opened.inert, true)
  assert.equal(opened.ariaHidden, 'true')
  assert.equal(opened.focus, '取消')
  assert.match(opened.topElement, /modal-backdrop/)

  await sendKey('Tab', 'Tab', 9)
  assert.equal(await page.evaluate('document.activeElement?.textContent'), '确认审批通过')
  await sendKey('Tab', 'Tab', 9)
  assert.equal(await page.evaluate('document.activeElement?.textContent'), '取消')
  await sendKey('Tab', 'Tab', 9, 8)
  assert.equal(await page.evaluate('document.activeElement?.textContent'), '确认审批通过')
  await sendKey('Escape', 'Escape', 27)
  await page.waitFor('document.querySelector("[role=dialog]") == null', 'dialog close')
  assert.equal(await page.evaluate('document.activeElement?.textContent'), '审批通过')

  await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] })
  const motion = await page.evaluate(`(() => {
    const spinner = document.createElement('span')
    spinner.className = 'spinner'
    document.body.append(spinner)
    const button = document.querySelector('.button')
    const result = {
      animation: getComputedStyle(spinner).animationName,
      transition: getComputedStyle(button).transitionDuration,
    }
    spinner.remove()
    return result
  })()`)
  assert.equal(motion.animation, 'none')
  assert.ok(Number.parseFloat(motion.transition) <= 0.0001)
})
