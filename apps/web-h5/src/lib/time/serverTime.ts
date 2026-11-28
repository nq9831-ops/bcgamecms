// 服务端时钟校准（03 §6.1）。禁止用设备本地时间判断封盘。
// 连接建立时调用 syncServerTime 校准偏移，之后每 30s 校正一次（由调用方定时触发）。

let offsetMs = 0 // serverTimeMs - Date.now()

export function syncServerTime(serverTimeMs: number): void {
  offsetMs = serverTimeMs - Date.now()
}

export function serverNow(): number {
  return Date.now() + offsetMs
}
