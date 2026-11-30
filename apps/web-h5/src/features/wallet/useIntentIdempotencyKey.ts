import { useRef } from 'react'
import { newIdempotencyKey } from '../../lib/api'

type IntentKey = { intent: string; key: string }

/**
 * 同一提交意图（金额/通道/收款账户）的失败重试复用同一幂等键；
 * 建单成功后调用 reset，下一次提交才会获得新键，避免被服务端当成重放。
 */
export function useIntentIdempotencyKey() {
  const current = useRef<IntentKey | null>(null)

  const keyFor = (intent: string) => {
    if (current.current?.intent !== intent) {
      current.current = { intent, key: newIdempotencyKey() }
    }
    return current.current.key
  }

  const reset = () => {
    current.current = null
  }

  return { keyFor, reset }
}
