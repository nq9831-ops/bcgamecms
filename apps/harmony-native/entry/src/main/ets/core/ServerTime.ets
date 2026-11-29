import { systemDateTime } from '@kit.BasicServicesKit'

export interface ServerTime {
  readonly serverTimeMs: number
  readonly receivedAtLocalMs: number
  readonly receivedAtMonotonicMs: number
  readonly offsetMs: number
}

export interface MonotonicClock {
  wallNowMs(): number
  monotonicNowMs(): number
}

const RFC3339_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/
const DAYS_IN_MONTH: number[] = [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]

function assertEpochMs(value: number, label: string): void {
  if (!Number.isSafeInteger(value)) {
    throw new TypeError(`${label} must be a safe integer timestamp in milliseconds`)
  }
}

function assertMonotonicMs(value: number, label: string): void {
  if (!Number.isFinite(value)) {
    throw new TypeError(`${label} must be a finite number of milliseconds`)
  }
}

function isValidRFC3339Calendar(value: string): boolean {
  const year = Number(value.slice(0, 4))
  const month = Number(value.slice(5, 7))
  const day = Number(value.slice(8, 10))
  const hour = Number(value.slice(11, 13))
  const minute = Number(value.slice(14, 16))
  const second = Number(value.slice(17, 19))
  const leapYear = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0)
  const monthIndex = month - 1
  const daysInMonth = month === 2 && leapYear ? 29 : DAYS_IN_MONTH[monthIndex]
  if (daysInMonth === undefined || day < 1 || day > daysInMonth) {
    return false
  }
  if (hour > 23 || minute > 59 || second > 59) {
    return false
  }
  if (!value.endsWith('Z')) {
    const offsetHour = Number(value.slice(-5, -3))
    const offsetMinute = Number(value.slice(-2))
    if (offsetHour > 23 || offsetMinute > 59) {
      return false
    }
  }
  return true
}

/** Captures drift once; device wall time is never consulted for later projections. */
export function calibrateServerTime(
  serverTimeMs: number,
  localNowMs: number,
  monotonicNowMs: number,
): ServerTime {
  assertEpochMs(serverTimeMs, 'Server time')
  assertEpochMs(localNowMs, 'Local time')
  assertMonotonicMs(monotonicNowMs, 'Monotonic time')
  return {
    serverTimeMs,
    receivedAtLocalMs: localNowMs,
    receivedAtMonotonicMs: monotonicNowMs,
    offsetMs: serverTimeMs - localNowMs,
  }
}

export function parseServerTime(
  value: string,
  localNowMs: number,
  monotonicNowMs: number,
): ServerTime {
  if (!RFC3339_PATTERN.test(value) || !isValidRFC3339Calendar(value)) {
    throw new TypeError('Server time must be a valid RFC3339 timestamp')
  }
  const serverTimeMs = Date.parse(value)
  if (!Number.isFinite(serverTimeMs)) {
    throw new TypeError('Server time must be a valid RFC3339 timestamp')
  }
  return calibrateServerTime(serverTimeMs, localNowMs, monotonicNowMs)
}

/** Projects the authoritative clock using only elapsed monotonic time. */
export function serverNow(calibration: ServerTime, monotonicNowMs: number): number {
  assertMonotonicMs(monotonicNowMs, 'Monotonic time')
  const elapsedMs = Math.round(monotonicNowMs - calibration.receivedAtMonotonicMs)
  const projectedMs = calibration.serverTimeMs + elapsedMs
  assertEpochMs(projectedMs, 'Projected server time')
  return projectedMs
}

export class SystemMonotonicClock implements MonotonicClock {
  wallNowMs(): number {
    return systemDateTime.getTime()
  }

  monotonicNowMs(): number {
    return systemDateTime.getUptime(systemDateTime.TimeType.STARTUP, false)
  }
}
