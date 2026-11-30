import { spawn } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const CHROME_PATH = process.env.CHROME_PATH ?? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'

export async function closeChrome(child, exit, profile, gracefulTimeoutMs = 2_000) {
  child.kill('SIGTERM')
  await Promise.race([exit, new Promise((resolve) => setTimeout(resolve, gracefulTimeoutMs))])
  if (child.exitCode === null && child.signalCode === null) {
    child.kill('SIGKILL')
    await exit
  }
  await rm(profile, { recursive: true, force: true, maxRetries: 10, retryDelay: 50 })
}

export async function waitFor(check, message, timeoutMs = 20_000) {
  const deadline = Date.now() + timeoutMs
  let lastError
  while (Date.now() < deadline) {
    try {
      const value = await check()
      if (value) return value
    } catch (error) {
      lastError = error
    }
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  throw new Error(`Timed out waiting for ${message}${lastError ? `: ${lastError.message}` : ''}`)
}

export class ChromePage {
  #socket
  #nextId = 0
  #pending = new Map()

  constructor(socket) {
    this.#socket = socket
    socket.addEventListener('message', (event) => {
      const message = JSON.parse(event.data)
      if (!message.id) return
      const pending = this.#pending.get(message.id)
      if (!pending) return
      this.#pending.delete(message.id)
      if (message.error) pending.reject(new Error(`${pending.method}: ${message.error.message}`))
      else pending.resolve(message.result)
    })
  }

  static async launch() {
    const profile = await mkdtemp(join(tmpdir(), 'bcgame-chrome-'))
    const child = spawn(CHROME_PATH, [
      '--headless=new',
      `--user-data-dir=${profile}`,
      '--remote-debugging-port=0',
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-background-networking',
      '--disable-component-update',
      '--disable-default-apps',
      '--disable-extensions',
      '--disable-gpu',
      '--metrics-recording-only',
      '--safebrowsing-disable-auto-update',
      'about:blank',
    ], { stdio: ['ignore', 'ignore', 'pipe'] })

    let stderr = ''
    child.stderr.setEncoding('utf8')
    child.stderr.on('data', (chunk) => { stderr += chunk })
    const exit = new Promise((resolve) => child.once('exit', resolve))

    try {
      const debugUrl = await waitFor(() => {
        if (child.exitCode !== null) throw new Error(`Chrome exited: ${stderr}`)
        return stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/)?.[1]
      }, 'Chrome DevTools endpoint')

      const targets = await waitFor(async () => {
        const response = await fetch(`http://127.0.0.1:${new URL(debugUrl).port}/json/list`)
        const pages = await response.json()
        return pages.find((target) => target.type === 'page')
      }, 'Chrome page target')
      const socket = new WebSocket(targets.webSocketDebuggerUrl)
      await new Promise((resolve, reject) => {
        socket.addEventListener('open', resolve, { once: true })
        socket.addEventListener('error', reject, { once: true })
      })
      const page = new ChromePage(socket)
      await page.send('Page.enable')
      await page.send('Runtime.enable')
      return {
        page,
        async close() {
          await Promise.race([
            this.page?.send('Browser.close').catch(() => undefined),
            new Promise((resolve) => setTimeout(resolve, 500)),
          ])
          socket.close()
          await closeChrome(child, exit, profile)
        },
      }
    } catch (error) {
      await closeChrome(child, exit, profile)
      throw error
    }
  }

  send(method, params = {}) {
    const id = ++this.#nextId
    return new Promise((resolve, reject) => {
      this.#pending.set(id, { method, resolve, reject })
      this.#socket.send(JSON.stringify({ id, method, params }))
    })
  }

  async evaluate(expression) {
    const result = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise: true,
      returnByValue: true,
    })
    if (result.exceptionDetails) {
      throw new Error(result.exceptionDetails.exception?.description ?? result.exceptionDetails.text)
    }
    return result.result.value
  }

  async setViewport(width, height) {
    await this.send('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: 1,
      mobile: false,
    })
  }

  async navigate(url) {
    await this.send('Page.navigate', { url })
    await this.waitFor('document.readyState === "complete"', 'document load')
  }

  async waitFor(expression, message) {
    return waitFor(async () => this.evaluate(expression), message)
  }

  async setOffline(offline) {
    await this.send('Network.enable')
    await this.send('Network.emulateNetworkConditions', {
      offline,
      latency: 0,
      downloadThroughput: 0,
      uploadThroughput: 0,
    })
  }
}
