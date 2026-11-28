// 本地时区的展示格式化（09 §1：服务端只存 UTC，展示由客户端处理）。
// 固定补零模式，避免受设备 locale 影响抖动；日期分组另见 walletFormat.dayGroupOf。

function pad2(value: number): string {
  return String(value).padStart(2, '0')
}

/** YYYY-MM-DD。 */
export function formatDate(ms: number): string {
  const date = new Date(ms)
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

/** YYYY-MM-DD HH:mm[:ss]（详情/流水行）。 */
export function formatDateTime(ms: number, options: { seconds?: boolean } = {}): string {
  const date = new Date(ms)
  const time = `${pad2(date.getHours())}:${pad2(date.getMinutes())}`
  const withSeconds = options.seconds ? `${time}:${pad2(date.getSeconds())}` : time
  return `${formatDate(ms)} ${withSeconds}`
}

/** MM-DD HH:mm（紧凑列表行）。 */
export function formatShortDateTime(ms: number): string {
  const date = new Date(ms)
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`
}
