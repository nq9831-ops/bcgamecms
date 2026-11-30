// 注单结果跟踪卡片：轮询已提交注单直至结算，展示 pending → 结果（任务书交付物 3）。
import { useQueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { api } from '../../lib/api'
import type { BetStatus } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { pollBetResult } from './pollBetResult'
import type { TrackedBet, TrackedBetStatus } from './resultStore'
import { useBetResults } from './resultStore'

const STATUS_LABEL_KEYS: Record<TrackedBetStatus, string> = {
  tracking: 'bet.result.pending',
  won: 'bet.result.won',
  lost: 'bet.result.lost',
  void: 'bet.result.void',
  timeout: 'bet.result.timeout',
  not_found: 'bet.result.notFound',
}

const STATUS_TEXT_CLASS: Record<TrackedBetStatus, string> = {
  tracking: 'text-warning-text',
  won: 'text-success-text',
  lost: 'text-danger-text',
  void: 'text-ink-3',
  timeout: 'text-warning-text',
  not_found: 'text-danger-text',
}

/** 结算态的注单状态（pollBetResult 保证不会返回 pending）。 */
const SETTLED_STATUS: Record<Exclude<BetStatus, 'pending'>, TrackedBetStatus> = {
  won: 'won',
  lost: 'lost',
  void: 'void',
}

function settledTrackedStatus(status: BetStatus): TrackedBetStatus {
  return status === 'pending' ? 'timeout' : SETTLED_STATUS[status]
}

function TrackedRow({
  bet,
  intervalMs,
  timeoutMs,
}: {
  bet: TrackedBet
  intervalMs?: number
  timeoutMs?: number
}) {
  const removeTracked = useBetResults((state) => state.removeTracked)
  const queryClient = useQueryClient()

  useEffect(() => {
    const controller = new AbortController()
    const { updateTracked } = useBetResults.getState()

    void pollBetResult({
      betId: bet.betId,
      getBet: (id) => api.records.getBet(id),
      intervalMs,
      timeoutMs,
      signal: controller.signal,
    }).then((outcome) => {
      // 卸载/关闭中止后不再写状态，避免测试与卸载后的无效更新。
      if (outcome.status === 'aborted') return
      if (outcome.status === 'settled') {
        updateTracked(bet.betId, {
          status: settledTrackedStatus(outcome.bet.status),
          payoutMinor: outcome.bet.payoutMinor,
        })
        // 结算会改变可用余额，刷新钱包汇总避免余额展示滞后。
        void queryClient.invalidateQueries({ queryKey: ['wallet', 'summary'] })
        return
      }
      updateTracked(bet.betId, { status: outcome.status })
    })

    return () => controller.abort()
  }, [bet.betId, intervalMs, timeoutMs, queryClient])

  const showPayout =
    bet.status === 'won' && bet.payoutMinor !== undefined && bet.payoutMinor > 0

  return (
    <li className="flex items-center justify-between gap-2 px-3 py-2">
      <div className="min-w-0">
        <div className="flex items-baseline gap-2">
          <span className="truncate text-[14px] font-medium text-ink">
            {t(`bet.${bet.market}`)}
          </span>
          {bet.tableName ? (
            <span className="truncate text-[12px] text-ink-3">{bet.tableName}</span>
          ) : null}
        </div>
        <div className="mt-0.5 font-num text-[12px] leading-4 text-ink-3 tabular-nums">
          {formatMoney(bet.stakeMinor, bet.currency)} · {t('bet.odds')} {bet.odds}
          {showPayout
            ? ` · ${t('bet.result.payout', {
                amount: formatMoney(bet.payoutMinor ?? 0, bet.currency),
              })}`
            : ''}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-1">
        <span
          className={`text-[13px] font-medium ${STATUS_TEXT_CLASS[bet.status]}`}
          aria-live="polite"
        >
          {t(STATUS_LABEL_KEYS[bet.status])}
        </span>
        <button
          type="button"
          onClick={() => removeTracked(bet.betId)}
          aria-label={t('bet.result.dismiss')}
          className="flex h-9 w-9 items-center justify-center text-ink-3 active:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          <svg
            aria-hidden="true"
            viewBox="0 0 24 24"
            className="h-4 w-4"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
          >
            <path d="m6 6 12 12M18 6 6 18" />
          </svg>
        </button>
      </div>
    </li>
  )
}

/**
 * 已提交注单的结果跟踪浮层：
 * - 无跟踪项时不渲染；位置由调用方通过 className 决定（Dock 常驻或叠放其上方）。
 * - 每项独立轮询，结算/超时/卸载即停止（见 pollBetResult）。
 */
export function BetResultTracker({
  className = '',
  intervalMs,
  timeoutMs,
}: {
  className?: string
  /** 测试用：缩短轮询间隔。 */
  intervalMs?: number
  /** 测试用：缩短轮询超时。 */
  timeoutMs?: number
}) {
  const tracked = useBetResults((state) => state.tracked)

  if (tracked.length === 0) return null

  return (
    <section
      data-testid="bet-result-tracker"
      aria-label={t('bet.result.title')}
      className={`fixed inset-x-0 z-30 mx-auto max-w-md px-3 ${className}`}
    >
      <ul className="divide-y-[0.5px] divide-separator rounded-card border-[0.5px] border-separator bg-surface-2/95 shadow-[0_-4px_16px_rgba(0,0,0,0.18)] backdrop-blur">
        {tracked.map((bet) => (
          <TrackedRow
            key={bet.betId}
            bet={bet}
            intervalMs={intervalMs}
            timeoutMs={timeoutMs}
          />
        ))}
      </ul>
    </section>
  )
}
