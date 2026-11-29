import type { ServerTime } from './types.ts'

const RFC3339_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/

function assertEpochMs(value: number, label: string): void {
  if (!Number.isSafeInteger(value)) {
    throw new TypeError(`${label} must be a safe integer epoch timestamp in milliseconds`)
  }
}

/** Captures serverTimeMs - deviceTimeMs at receipt; network latency is not guessed. */
export function calibrateServerTime(serverTimeMs: number, localNowMs: number): ServerTime {
  assertEpochMs(serverTimeMs, 'Server time')
  assertEpochMs(localNowMs, 'Local time')
  return {
    serverTimeMs,
    receivedAtLocalMs: localNowMs,
    offsetMs: serverTimeMs - localNowMs,
  }
}

export function parseServerTime(value: string, localNowMs: number): ServerTime {
  if (!RFC3339_PATTERN.test(value)) {
    throw new TypeError('Server time must be an RFC3339 timestamp')
  }
  const serverTimeMs = Date.parse(value)
  if (!Number.isFinite(serverTimeMs)) {
    throw new TypeError('Server time must be a valid RFC3339 timestamp')
  }
  return calibrateServerTime(serverTimeMs, localNowMs)
}

/** Projects the calibrated server clock forward using only elapsed device time. */
export function serverNow(calibration: ServerTime, localNowMs: number): number {
  assertEpochMs(localNowMs, 'Local time')
  return localNowMs + calibration.offsetMs
}
