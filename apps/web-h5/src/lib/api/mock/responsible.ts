// 内存负责任博彩状态（测试/离线开发默认数据源），语义对齐网关 /v1/rg/*：
// 降额立即、提额/移除进入 24h pending；自我排除拒绝一切新变更；冷静期可升级为
// 自我排除；心跳累计会话/当日时长，达阈值产生 online_time 提醒。错误以 ApiError
// 抛出（code 为 RG_*），与远端实现一致，页面用同一套错误码映射。
import { serverNow } from '../../time/serverTime'
import { ApiError } from '../http/errors'
import type {
  CoolingOffDuration,
  HelpResource,
  ResponsiblePeriodStats,
  ResponsibleReminder,
  ResponsibleRestriction,
  ResponsibleStats,
  ResponsibleStatus,
  SelfExclusionDuration,
  SetLimitInput,
  SetLimitResult,
} from '../types'
import { mockResolve } from './delay'

const DAY_MS = 86_400_000
const LIMIT_INCREASE_DELAY_MS = DAY_MS
const HEARTBEAT_SECONDS = 60
const ONLINE_REMINDER_SECONDS = 4 * 60 * 60
const MIN_DURATION_SECONDS = 300
const MAX_DURATION_SECONDS = 86_400

const COOLING_MS: Record<CoolingOffDuration, number> = {
  '24h': DAY_MS,
  '7d': 7 * DAY_MS,
  '30d': 30 * DAY_MS,
}

const DEFAULT_HELP: HelpResource[] = [
  { label: 'Gambling Therapy', url: 'https://www.gamblingtherapy.org' },
  { label: 'GamCare', url: 'https://www.gamcare.org.uk', phone: '0808 8020 133' },
]

const ZERO_STATS: ResponsiblePeriodStats = {
  depositsMinor: 0,
  wagersMinor: 0,
  netMinor: 0,
  lossMinor: 0,
}

/** 演示用量（CNY）：日 < 周 < 月，净亏损为负、loss 取 max(-net,0)。 */
function seedUsage(): Map<string, ResponsibleStats> {
  return new Map<string, ResponsibleStats>([
    ['CNY', {
      day: { depositsMinor: 128_000, wagersMinor: 256_000, netMinor: -32_000, lossMinor: 32_000 },
      week: { depositsMinor: 640_000, wagersMinor: 1_280_000, netMinor: -96_000, lossMinor: 96_000 },
      month: { depositsMinor: 2_560_000, wagersMinor: 5_120_000, netMinor: -128_000, lossMinor: 128_000 },
    }],
  ])
}

type PendingRow = {
  id: string
  currency: string
  kind: number
  period: number
  value: number | null
  effectiveAtMs: number
}

let limits = new Map<string, number>()
let pending: PendingRow[] = []
let restrictions: ResponsibleRestriction[] = []
let reminders: ResponsibleReminder[] = []
let usage = seedUsage()
let sessionSeconds = new Map<string, number>()
let lastSessionId: string | null = null
let dailySeconds = 0
let onlineReminded = new Set<string>()
let sequence = 0

function nextId(prefix: string): string {
  sequence += 1
  return `${prefix}-${String(sequence).padStart(4, '0')}`
}

function rgError(code: string, status: number, message: string): ApiError {
  return new ApiError({ code, message, status })
}

function limitKey(currency: string, kind: number, period: number): string {
  return `${currency}|${kind}|${period}`
}

function isDurationKind(kind: number): boolean {
  return kind === 4 || kind === 5
}

/** 结构校验，对齐网关 validateLimit：金额 >=0，时长 300..86400 秒，kind/period 匹配。 */
function validateLimitInput(input: SetLimitInput): void {
  const { kind, period, value } = input
  const invalid = (detail: string) => rgError('RG_INVALID_REQUEST', 400, detail)
  if (kind === 1 || kind === 2 || kind === 3) {
    if (period < 1 || period > 3) throw invalid('kind does not support period')
  } else if (kind === 4) {
    if (period !== 4) throw invalid('session duration requires period 4')
  } else if (kind === 5) {
    if (period !== 1) throw invalid('daily duration requires period 1')
  } else {
    throw invalid('unknown kind')
  }
  if (value === null) return
  if (!Number.isInteger(value)) throw invalid('value must be an integer')
  if (isDurationKind(kind)) {
    if (value < MIN_DURATION_SECONDS || value > MAX_DURATION_SECONDS) {
      throw invalid('duration out of range')
    }
  } else if (value < 0) {
    throw invalid('amount must be >= 0')
  }
}

function activeRestrictions(now: number): ResponsibleRestriction[] {
  return restrictions
    .filter((item) => item.startsAtMs <= now && (item.endsAtMs === null || item.endsAtMs > now))
    .sort((a, b) => a.startsAtMs - b.startsAtMs || a.id.localeCompare(b.id))
}

/** 最具保护性的活跃限制：自我排除优先于冷静期。 */
function protectiveRestriction(now: number): ResponsibleRestriction | null {
  const active = activeRestrictions(now)
  return active.find((item) => item.kind === 2) ?? active[0] ?? null
}

function selfExclusionActive(now: number): boolean {
  return activeRestrictions(now).some((item) => item.kind === 2)
}

function resolveCurrency(currency?: string): string {
  const trimmed = currency?.trim()
  return trimmed && trimmed !== '' ? trimmed : 'CNY'
}

function statsFor(currency: string): ResponsibleStats {
  return usage.get(currency) ?? { day: ZERO_STATS, week: ZERO_STATS, month: ZERO_STATS }
}

function currentSessionSeconds(): number {
  return lastSessionId === null ? 0 : sessionSeconds.get(lastSessionId) ?? 0
}

/** 剩余额度 = value - used（对齐网关 Status）：金额类按周期取存款/投注/亏损用量，
 * 时长类取本次会话/当日秒数；超限保留负值，不钳制。 */
function limitRemaining(kind: number, period: number, value: number, currency: string): number {
  if (kind === 4) return value - currentSessionSeconds()
  if (kind === 5) return value - dailySeconds
  const stats = statsFor(currency)
  const bucket = period === 1 ? stats.day : period === 2 ? stats.week : stats.month
  const used = kind === 1 ? bucket.depositsMinor : kind === 3 ? bucket.wagersMinor : bucket.lossMinor
  return value - used
}

export function getStatus(currency?: string): Promise<ResponsibleStatus> {
  const resolved = resolveCurrency(currency)
  const now = serverNow()

  // 生效限额：本币种金额限额 + 所有币种的时长限额（按 kind/period 取最严最小值）。
  const grouped = new Map<string, number>()
  for (const [key, value] of limits) {
    const [rowCurrency, kindRaw, periodRaw] = key.split('|')
    const kind = Number(kindRaw)
    const period = Number(periodRaw)
    if (rowCurrency !== resolved && !isDurationKind(kind)) continue
    const groupKey = `${kind}|${period}`
    const previous = grouped.get(groupKey)
    grouped.set(groupKey, previous === undefined ? value : Math.min(previous, value))
  }
  const limitRows = [...grouped.entries()]
    .map(([groupKey, value]) => {
      const [kindRaw, periodRaw] = groupKey.split('|').map(Number)
      const kind = kindRaw as 1 | 2 | 3 | 4 | 5
      const period = periodRaw as 1 | 2 | 3 | 4
      return { kind, period, value, remaining: limitRemaining(kind, period, value, resolved) }
    })
    .sort((a, b) => a.kind - b.kind || a.period - b.period)

  const pendingRows = pending
    .filter((row) => row.currency === resolved)
    .sort((a, b) => a.effectiveAtMs - b.effectiveAtMs || a.id.localeCompare(b.id))
    .map((row) => ({
      id: row.id,
      kind: row.kind,
      period: row.period,
      value: row.value,
      effectiveAtMs: row.effectiveAtMs,
    }))

  const day = statsFor(resolved).day
  return mockResolve({
    currency: resolved,
    restrictions: activeRestrictions(now),
    limits: limitRows,
    pending: pendingRows,
    usage: {
      depositsMinor: day.depositsMinor,
      wagersMinor: day.wagersMinor,
      netMinor: day.netMinor,
      lossMinor: day.lossMinor,
      sessionSeconds: currentSessionSeconds(),
      dailySeconds,
    },
    reminders: reminders.map((item) => ({ ...item })),
    marketingBlocked: selfExclusionActive(now),
    help: DEFAULT_HELP.map((item) => ({ ...item })),
  })
}

export function getStats(currency?: string): Promise<ResponsibleStats> {
  const stats = statsFor(resolveCurrency(currency))
  return mockResolve({
    day: { ...stats.day },
    week: { ...stats.week },
    month: { ...stats.month },
  })
}

export function setLimit(input: SetLimitInput): Promise<SetLimitResult> {
  validateLimitInput(input)
  const now = serverNow()
  if (selfExclusionActive(now)) {
    return Promise.reject(rgError('RG_RESTRICTION_ACTIVE', 409, 'responsible.error.restrictionActive'))
  }
  const currency = resolveCurrency(input.currency)
  const key = limitKey(currency, input.kind, input.period)
  const current = limits.get(key)
  const existing = pending.find(
    (row) => row.currency === currency && row.kind === input.kind && row.period === input.period,
  )

  // 移除限额（value=null）按调高处理：进入 pending。
  if (input.value === null) {
    if (current === undefined) {
      return Promise.reject(rgError('RG_INVALID_REQUEST', 400, 'responsible.error.invalidRequest'))
    }
    if (existing) {
      return Promise.reject(rgError('RG_RESTRICTION_ACTIVE', 409, 'responsible.error.restrictionActive'))
    }
    const row: PendingRow = {
      id: nextId('chg'), currency, kind: input.kind, period: input.period,
      value: null, effectiveAtMs: now + LIMIT_INCREASE_DELAY_MS,
    }
    pending.push(row)
    return mockResolve({ pending: true, change: toPending(row) })
  }

  // 首次设置或降额（含相等）立即生效，并撤销同键 pending。
  if (current === undefined || input.value <= current) {
    if (existing) pending = pending.filter((row) => row.id !== existing.id)
    limits.set(key, input.value)
    return mockResolve({ pending: false })
  }

  // 提额：已有 pending 时拒绝，否则进入 24h 待生效。
  if (existing) {
    return Promise.reject(rgError('RG_RESTRICTION_ACTIVE', 409, 'responsible.error.restrictionActive'))
  }
  const row: PendingRow = {
    id: nextId('chg'), currency, kind: input.kind, period: input.period,
    value: input.value, effectiveAtMs: now + LIMIT_INCREASE_DELAY_MS,
  }
  pending.push(row)
  return mockResolve({ pending: true, change: toPending(row) })
}

function toPending(row: PendingRow) {
  return {
    id: row.id,
    kind: row.kind,
    period: row.period,
    value: row.value,
    effectiveAtMs: row.effectiveAtMs,
  }
}

export function cancelLimitChange(id: string): Promise<void> {
  const index = pending.findIndex((row) => row.id === id)
  if (index === -1) {
    return Promise.reject(rgError('NOT_FOUND', 404, 'limit change not found'))
  }
  pending.splice(index, 1)
  return mockResolve(undefined)
}

function calendarEnd(now: number, duration: SelfExclusionDuration): number | null {
  if (duration === 'permanent') return null
  const date = new Date(now)
  if (duration === '6m') date.setUTCMonth(date.getUTCMonth() + 6)
  else date.setUTCFullYear(date.getUTCFullYear() + 1)
  return date.getTime()
}

export function startCoolingOff(duration: CoolingOffDuration): Promise<ResponsibleRestriction> {
  const ms = COOLING_MS[duration]
  if (ms === undefined) {
    return Promise.reject(rgError('RG_INVALID_REQUEST', 422, 'responsible.error.invalidRequest'))
  }
  const now = serverNow()
  const active = protectiveRestriction(now)
  if (active) {
    return Promise.reject(rgError('RG_RESTRICTION_ACTIVE', 409, 'responsible.error.restrictionActive'))
  }
  const restriction: ResponsibleRestriction = {
    id: nextId('rg'), kind: 1, startsAtMs: now, endsAtMs: now + ms, reason: '',
  }
  restrictions.push(restriction)
  return mockResolve(restriction)
}

export function startSelfExclusion(duration: SelfExclusionDuration): Promise<ResponsibleRestriction> {
  if (duration !== '6m' && duration !== '1y' && duration !== 'permanent') {
    return Promise.reject(rgError('RG_INVALID_REQUEST', 422, 'responsible.error.invalidRequest'))
  }
  const now = serverNow()
  // 已有自我排除拒绝一切新限制；已有冷静期可升级为自我排除。
  if (selfExclusionActive(now)) {
    return Promise.reject(rgError('RG_RESTRICTION_ACTIVE', 409, 'responsible.error.restrictionActive'))
  }
  const restriction: ResponsibleRestriction = {
    id: nextId('rg'), kind: 2, startsAtMs: now, endsAtMs: calendarEnd(now, duration), reason: '',
  }
  restrictions.push(restriction)
  return mockResolve(restriction)
}

function validSessionId(sessionId: string): boolean {
  return sessionId.length > 0 && sessionId.length <= 64 && /^[A-Za-z0-9_-]+$/.test(sessionId)
}

export function activity(sessionId: string): Promise<ResponsibleReminder[]> {
  if (!validSessionId(sessionId)) {
    return Promise.reject(rgError('RG_INVALID_REQUEST', 400, 'responsible.error.invalidRequest'))
  }
  const firstBeat = !sessionSeconds.has(sessionId)
  const added = firstBeat ? 0 : HEARTBEAT_SECONDS
  const total = (sessionSeconds.get(sessionId) ?? 0) + added
  sessionSeconds.set(sessionId, total)
  lastSessionId = sessionId
  dailySeconds += added

  if (total >= ONLINE_REMINDER_SECONDS && !onlineReminded.has(sessionId)) {
    onlineReminded.add(sessionId)
    reminders.push({ id: nextId('rem'), kind: 'online_time', createdAtMs: serverNow() })
  }
  return mockResolve(reminders.map((item) => ({ ...item })))
}

export function ackReminder(id: string): Promise<void> {
  const index = reminders.findIndex((item) => item.id === id)
  if (index === -1) {
    return Promise.reject(rgError('NOT_FOUND', 404, 'reminder not found'))
  }
  reminders.splice(index, 1)
  return mockResolve(undefined)
}

export function resetResponsible(): void {
  limits = new Map()
  pending = []
  restrictions = []
  reminders = []
  usage = seedUsage()
  sessionSeconds = new Map()
  lastSessionId = null
  dailySeconds = 0
  onlineReminded = new Set()
  sequence = 0
}

/** 测试用：直接植入未确认提醒（横幅/ack 用例）。 */
export function seedResponsibleReminders(next: ResponsibleReminder[]): void {
  reminders = next.map((item) => ({ ...item }))
}

/** 测试用：植入会话已累计秒数（在线提醒阈值用例）。 */
export function seedResponsibleSessionSeconds(sessionId: string, seconds: number): void {
  sessionSeconds.set(sessionId, seconds)
  lastSessionId = sessionId
}