// 钱包页共用的金额/时间格式化与分组工具（03 §5.5、§9.3）。
// 金额本身仍只通过 lib/money/formatMoney 展示，本文件只做整数分换算与费率/时间格式化。

const DAY_MS = 24 * 60 * 60 * 1000

const CLOCK_FORMATTER = new Intl.DateTimeFormat('zh-CN', {
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
})

const PERCENT_FORMATTER = new Intl.NumberFormat('zh-CN', {
  style: 'percent',
  maximumFractionDigits: 2,
})

/** 「元」输入（纯数字字符串）转整数分；非法或非安全整数返回 null。 */
export function parseYuanToMinor(value: string): number | null {
  const trimmed = value.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const major = Number(trimmed)
  if (!Number.isSafeInteger(major)) return null
  const minor = major * 100
  return Number.isSafeInteger(minor) ? minor : null
}

/** 通道费率（万分比）换算成整数分手续费，向上取整避免少收。 */
export function computeFeeMinor(amountMinor: number, feeBps: number): number {
  if (feeBps <= 0 || amountMinor <= 0) return 0
  return Math.ceil((amountMinor * feeBps) / 10_000)
}

/** feeBps（万分比）→ 本地化百分比，如 50 → 0.5%。 */
export function formatFeeRate(feeBps: number): string {
  return PERCENT_FORMATTER.format(feeBps / 10_000)
}

/** 流水行时间 HH:mm（分组标题已给出日期，行内只展示时刻）。 */
export function formatClock(atMs: number): string {
  return CLOCK_FORMATTER.format(new Date(atMs))
}

export type DayGroup = 'today' | 'yesterday' | 'earlier'

/** 按用户本地时区把时间戳归入今日 / 昨日 / 更早。 */
export function dayGroupOf(atMs: number, nowMs: number): DayGroup {
  const startOfToday = new Date(nowMs)
  startOfToday.setHours(0, 0, 0, 0)
  const startOfTodayMs = startOfToday.getTime()
  if (atMs >= startOfTodayMs) return 'today'
  if (atMs >= startOfTodayMs - DAY_MS) return 'yesterday'
  return 'earlier'
}

/** 打码差额展示辅助：required 与已完成百分比 → 还需投注额。 */
export function wagerRemainingMinor(requiredMinor: number, progressPercent: number): number {
  const done = Math.round((requiredMinor * progressPercent) / 100)
  return Math.max(0, requiredMinor - done)
}
