import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { access, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import * as chromeModule from './chrome.mjs'

async function exists(path) {
  try {
    await access(path)
    return true
  } catch {
    return false
  }
}

test('CDP error rejects the matching request with its method name', async () => {
  class FakeSocket {
    listeners = new Map()
    sent = []
    addEventListener(type, listener) {
      this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener])
    }
    send(payload) { this.sent.push(JSON.parse(payload)) }
    receive(message) {
      for (const listener of this.listeners.get('message') ?? []) listener({ data: JSON.stringify(message) })
    }
  }
  const socket = new FakeSocket()
  const page = new chromeModule.ChromePage(socket)
  const pending = page.send('Missing.command')
  socket.receive({ id: socket.sent[0].id, error: { message: 'command failed' } })
  await assert.rejects(pending, /Missing\.command: command failed/)
})

test('Chrome SIGKILL 后等待进程退出，再清理 profile 目录', async () => {
  assert.equal(typeof chromeModule.closeChrome, 'function')
  const profile = await mkdtemp(join(tmpdir(), 'bcgame-chrome-test-'))
  const child = new EventEmitter()
  child.exitCode = null
  child.signalCode = null
  const signals = []
  child.kill = (signal) => {
    signals.push(signal)
    if (signal === 'SIGKILL') {
      setTimeout(() => {
        child.signalCode = 'SIGKILL'
        child.emit('exit', null, 'SIGKILL')
      }, 20)
    }
    return true
  }
  const exit = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  const closing = chromeModule.closeChrome(child, exit, profile, 10)
  await new Promise((resolve) => setTimeout(resolve, 5))
  assert.equal(await exists(profile), true, 'SIGKILL 尚未退出时不能删除 profile')
  await closing

  assert.deepEqual(signals, ['SIGTERM', 'SIGKILL'])
  assert.equal(await exists(profile), false)
  await rm(profile, { recursive: true, force: true })
})
