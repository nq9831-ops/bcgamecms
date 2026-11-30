import {
  calibrateServerTime,
  serverNow as projectedServerNow,
  type ServerTime,
} from '@bcgame/fullend-contracts'

function monotonicNow(): number {
  return globalThis.performance?.now?.() ?? Date.now()
}

let calibration: ServerTime = calibrateServerTime(Date.now(), Date.now(), monotonicNow())

export function syncServerTime(serverTimeMs: number): number {
  calibration = calibrateServerTime(serverTimeMs, Date.now(), monotonicNow())
  return projectedServerNow(calibration, monotonicNow())
}

export function serverNow(): number {
  return projectedServerNow(calibration, monotonicNow())
}
