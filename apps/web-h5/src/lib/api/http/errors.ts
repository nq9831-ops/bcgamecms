// API 错误类型与包络解析复用平台中立契约；H5 只补充网络/超时/中止错误。
import { ApiError } from '@bcgame/fullend-contracts'

export { ApiError, parseApiError } from '@bcgame/fullend-contracts'
export type { ApiErrorInit } from '@bcgame/fullend-contracts'

/** 超时（客户端 AbortController 触发）：status 0 表示未拿到响应。 */
export function timeoutError(timeoutMs: number): ApiError {
  return new ApiError({
    code: 'TIMEOUT',
    message: `Request timed out after ${timeoutMs}ms`,
    status: 0,
    retryable: true,
  })
}

/** 调用方主动中止（轮询取消/页面卸载），不重试。 */
export function abortedError(): ApiError {
  return new ApiError({
    code: 'ABORTED',
    message: 'Request aborted',
    status: 0,
    retryable: false,
  })
}

export function networkError(cause: unknown): ApiError {
  const message = cause instanceof Error ? cause.message : String(cause)
  return new ApiError({ code: 'NETWORK_ERROR', message, status: 0, retryable: true })
}
