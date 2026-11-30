import { describe, expect, it, vi } from 'vitest'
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

  it('设备 wall clock 跳变时不改变单调投影', () => {
    vi.spyOn(Date, 'now').mockReturnValue(1_000_000)
    vi.spyOn(performance, 'now').mockReturnValue(100)
    syncServerTime(1_005_000)
    vi.mocked(Date.now).mockReturnValue(86_500_000)
    vi.mocked(performance.now).mockReturnValue(1_600)
    expect(serverNow()).toBe(1_006_500)
    vi.restoreAllMocks()
  })
})
