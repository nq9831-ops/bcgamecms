import { useEffect, useRef, useState } from 'react'
import type { BetMarket } from '../lib/api/types'
import { t } from '../lib/i18n'

export type OddsFlash = 'up' | 'down'

const marketClass: Record<BetMarket, string> = {
  banker: 'text-banker',
  player: 'text-player',
  tie: 'text-tie',
  bankerPair: 'text-ink',
  playerPair: 'text-ink',
}

export type OddsButtonProps = {
  market: BetMarket
  /** 赔率字符串（如 "1.95"），展示为等宽字体。 */
  odds: string
  selected?: boolean
  disabled?: boolean
  onSelect?: (market: BetMarket) => void
}

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function CheckIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 16 16"
      className="h-3.5 w-3.5 text-selected"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="m3 8.5 3.2 3.2L13 5" />
    </svg>
  )
}

/**
 * 赔率按钮（真人桌台投注项，03 §5.3 / §6.2）。
 * - 语义色：庄红 / 闲蓝 / 和绿（固定 --tie）/ 对子中性 ink。
 * - 赔率变化闪烁一次 1.2s：升 success、降 danger；prefers-reduced-motion 时关闭。
 * - aria-pressed 表达选中；disabled 同时设 aria-disabled；最小触控 44。
 */
export function OddsButton({
  market,
  odds,
  selected = false,
  disabled = false,
  onSelect,
}: OddsButtonProps) {
  const [flash, setFlash] = useState<OddsFlash | null>(null)
  const previousOddsRef = useRef(odds)

  useEffect(() => {
    const previous = previousOddsRef.current
    previousOddsRef.current = odds
    if (previous === odds) return

    const from = Number.parseFloat(previous)
    const to = Number.parseFloat(odds)
    if (!Number.isFinite(from) || !Number.isFinite(to) || from === to) return
    // 减少动态偏好下不做颜色闪烁（03 §7、27 §9）。
    if (prefersReducedMotion()) return

    setFlash(to > from ? 'up' : 'down')
    const timer = window.setTimeout(() => setFlash(null), 1200)
    return () => window.clearTimeout(timer)
  }, [odds])

  const flashClass =
    flash === 'up' ? 'text-success-text' : flash === 'down' ? 'text-danger-text' : 'text-ink'

  return (
    <button
      type="button"
      aria-label={`${t(`bet.${market}`)} ${odds}`}
      aria-pressed={selected}
      aria-disabled={disabled}
      disabled={disabled}
      onClick={() => onSelect?.(market)}
      className={`flex min-h-11 w-full items-center justify-between gap-2 rounded-control border px-3 py-2 transition-colors duration-300 motion-reduce:transition-none disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
        selected
          ? 'border-selected bg-selected/10'
          : 'border-separator bg-surface active:bg-surface-2'
      }`}
    >
      <span className={`flex items-center gap-1 text-[15px] font-semibold ${marketClass[market]}`}>
        {selected ? <CheckIcon /> : null}
        {t(`bet.${market}`)}
      </span>
      <span
        className={`font-num text-[17px] font-medium tabular-nums transition-colors duration-300 motion-reduce:transition-none ${flashClass}`}
      >
        {flash ? (
          <span aria-hidden="true" className="mr-0.5 text-[10px] align-middle">
            {flash === 'up' ? '▲' : '▼'}
          </span>
        ) : null}
        {odds}
      </span>
    </button>
  )
}

export default OddsButton
