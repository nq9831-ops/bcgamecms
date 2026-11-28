// 注单结果轮询：下单成功后以固定间隔查询注单，直到 won/lost/void、超时或中止。
// 纯函数 + 注入 getBet，便于假定时器测试；组件只负责取消与展示。
import type { BetRecord, BetStatus } from '../../lib/api'

export type PollBetOutcome =
  | { status: 'settled'; bet: BetRecord }
  | { status: 'timeout' }
  | { status: 'not_found' }
  | { status: 'aborted' }

export type PollBetOptions = {
  betId: string
  getBet: (id: string) => Promise<BetRecord | null>
  intervalMs?: number
  timeoutMs?: number
  /** 仍为 pending 时回调（可更新派彩等中间态）。 */
  onUpdate?: (bet: BetRecord) => void
  signal?: AbortSignal
}

export const DEFAULT_POLL_INTERVAL_MS = 1_500
/** 上限 15s：超过则交回记录页确认，避免无限轮询。 */
export const DEFAULT_POLL_TIMEOUT_MS = 15_000

export function isSettledStatus(status: BetStatus): boolean {
  return status === 'won' || status === 'lost' || status === 'void'
}

export function pollBetResult({
  betId,
  getBet,
  intervalMs = DEFAULT_POLL_INTERVAL_MS,
  timeoutMs = DEFAULT_POLL_TIMEOUT_MS,
  onUpdate,
  signal,
}: PollBetOptions): Promise<PollBetOutcome> {
  return new Promise((resolve) => {
    let timer: ReturnType<typeof setTimeout> | null = null
    let done = false
    const startedAt = Date.now()

    const finish = (outcome: PollBetOutcome) => {
      if (done) return
      done = true
      if (timer !== null) {
        clearTimeout(timer)
        timer = null
      }
      signal?.removeEventListener('abort', onAbort)
      resolve(outcome)
    }

    const onAbort = () => finish({ status: 'aborted' })
    if (signal?.aborted) {
      finish({ status: 'aborted' })
      return
    }
    signal?.addEventListener('abort', onAbort, { once: true })

    const schedule = () => {
      if (done) return
      const remaining = timeoutMs - (Date.now() - startedAt)
      if (remaining <= 0) {
        finish({ status: 'timeout' })
        return
      }
      timer = setTimeout(() => {
        timer = null
        void tick()
      }, Math.min(intervalMs, remaining))
    }

    const tick = async () => {
      if (done) return
      // 请求可能慢于间隔：每次进入都先检查总时长上限。
      if (Date.now() - startedAt >= timeoutMs) {
        finish({ status: 'timeout' })
        return
      }
      try {
        const bet = await getBet(betId)
        if (done) return
        if (!bet) {
          finish({ status: 'not_found' })
          return
        }
        if (isSettledStatus(bet.status)) {
          finish({ status: 'settled', bet })
          return
        }
        onUpdate?.(bet)
      } catch {
        // 单次网络失败不终止：等待下一轮，直到超时。
      }
      schedule()
    }

    void tick()
  })
}
