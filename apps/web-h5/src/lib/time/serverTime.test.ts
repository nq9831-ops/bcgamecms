import { describe, expect, it } from 'vitest'
import { serverNow, syncServerTime } from './serverTime'

describe('serverTime（服务端时钟校准，03 §6.1）', () => {
  it('syncServerTime 校准偏移后 serverNow 返回服务端时间', () => {
    const local = Date.now()
    const server = local + 5000 // 服务端比本地快 5s
    syncServerTime(server)

    const now = serverNow()
    // 校准后 serverNow 应接近服务端时间
    expect(Math.abs(now - server)).toBeLessThan(100)
    // 且明显偏离本地时间（偏移 5s 已生效）
    expect(now - local).toBeGreaterThan(4000)
  })

  it('重新 sync 覆盖旧偏移', () => {
    const server = Date.now() // 偏移归零
    syncServerTime(server)
    expect(Math.abs(serverNow() - Date.now())).toBeLessThan(100)
  })
})
