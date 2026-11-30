import { useMemo, useState } from 'react'
import { useLocation } from 'react-router-dom'
import { Sheet } from '../../components/Sheet'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { Currency } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { BetResultTracker } from './BetResultTracker'
import type { TrackBetInput } from './resultStore'
import { useBetResults } from './resultStore'
import type { BetSelection } from './store'
import {
  DEFAULT_MAX_STAKE_MINOR,
  potentialWinMinor,
  useBetSlip,
  useBetSlipTotal,
} from './store'

// 真人桌台沉浸式：TabBar 隐藏时 Dock 贴底。
const IMMERSIVE_PATTERN = /^\/table\/[^/]+/

/** 金额输入（元 → 分）：仅接受最多两位小数的数字。 */
const MAJOR_INPUT_PATTERN = /^\d*(\.\d{0,2})?$/

function SelectionRow({
  selection,
  onRemove,
  disabled,
}: {
  selection: BetSelection
  onRemove: (id: string) => void
  disabled: boolean
}) {
  const setStake = useBetSlip((state) => state.setStake)
  const [draft, setDraft] = useState(() => (selection.stakeMinor / 100).toFixed(2))

  const limitMaxMinor = selection.limitMaxMinor ?? DEFAULT_MAX_STAKE_MINOR
  const overLimit = selection.stakeMinor > limitMaxMinor
  const currency: Currency = selection.currency ?? 'CNY'

  const handleChange = (text: string) => {
    if (!MAJOR_INPUT_PATTERN.test(text)) return
    setDraft(text)
    const major = Number(text)
    const minor = text.trim() === '' || !Number.isFinite(major) ? 0 : Math.round(major * 100)
    setStake(selection.id, minor)
  }

  return (
    <li className="py-3">
      <div className="flex items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="truncate text-[15px] font-medium text-ink">
            {t(`bet.${selection.market}`)}
          </div>
          <div className="mt-0.5 text-[12px] leading-4 text-ink-3">
            {t('bet.odds')} <span className="font-num tabular-nums">{selection.odds}</span>
            {selection.tableName ? ` · ${selection.tableName}` : ''}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <input
            type="text"
            inputMode="decimal"
            value={draft}
            onChange={(event) => handleChange(event.target.value)}
            disabled={disabled}
            aria-label={`${t('bet.stake')} ${t(`bet.${selection.market}`)}`}
            aria-invalid={overLimit}
            className={`h-11 w-20 rounded-control border bg-surface-2 px-2 text-right font-num text-[15px] text-ink tabular-nums focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              overLimit ? 'border-danger' : 'border-separator'
            }`}
          />
          <span className="text-[12px] text-ink-3">{currency}</span>
          <button
            type="button"
            onClick={() => onRemove(selection.id)}
            disabled={disabled}
            aria-label={`${t('bet.remove')} ${t(`bet.${selection.market}`)}`}
            className="flex h-11 w-11 items-center justify-center text-ink-3 active:text-danger-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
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
      </div>
      {overLimit ? (
        <p className="mt-1 text-[13px] leading-[18px] text-danger-text">
          {t('bet.error.limit', { max: formatMoney(limitMaxMinor, currency) })}
        </p>
      ) : null}
    </li>
  )
}

/**
 * 底部注单条 + 投注确认 Sheet（03 §5.4 / 27 §7.2）。
 * - 无选择时不渲染；沉浸式桌台贴底，其余页面位于 TabBar 上方。
 * - 确认逐项提交 api.game.placeBet：全部成功 → Toast + 清空 + 关闭；失败保留选择。
 */
export function BetSlipDock() {
  const toast = useToast()
  const { pathname } = useLocation()
  const selections = useBetSlip((state) => state.selections)
  const remove = useBetSlip((state) => state.remove)
  const locked = useBetSlip((state) => state.locked)
  const totalMinor = useBetSlipTotal()
  const track = useBetResults((state) => state.track)
  const [open, setOpen] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  const count = selections.length
  const currency: Currency = selections[0]?.currency ?? 'CNY'
  const immersive = IMMERSIVE_PATTERN.test(pathname)

  const potentialWin = useMemo(() => potentialWinMinor(selections), [selections])
  const invalid = selections.some(
    (item) =>
      item.stakeMinor <= 0 ||
      item.stakeMinor > (item.limitMaxMinor ?? DEFAULT_MAX_STAKE_MINOR),
  )

  // 结果跟踪层：Dock 无选择时占据其位置，有选择时叠放于 Dock 上方。
  const trackerBottom = immersive
    ? count > 0
      ? 'bottom-[calc(env(safe-area-inset-bottom)+76px)]'
      : 'bottom-[calc(env(safe-area-inset-bottom)+8px)]'
    : count > 0
      ? 'bottom-[calc(50px+env(safe-area-inset-bottom)+76px)]'
      : 'bottom-[calc(50px+env(safe-area-inset-bottom)+8px)]'
  const desktopTrackerPosition = count > 0
    ? 'desktop:right-6 desktop:bottom-[calc(env(safe-area-inset-bottom)+6rem)] desktop:left-auto desktop:w-96'
    : 'desktop:right-6 desktop:bottom-[calc(env(safe-area-inset-bottom)+1.5rem)] desktop:left-auto desktop:w-96'
  const trackerClassName = `${trackerBottom} ${desktopTrackerPosition}`

  if (count === 0) return <BetResultTracker className={trackerClassName} />

  const totalLabel = formatMoney(totalMinor, currency)

  const handleSubmit = async () => {
    if (submitting || invalid || locked) return
    setSubmitting(true)
    const placed: TrackBetInput[] = []
    try {
      for (const selection of selections) {
        const result = await api.game.placeBet({
          tableId: selection.tableId ?? selection.id.split(':')[0] ?? '',
          roundId: selection.roundId ?? '',
          gameId: selection.gameId,
          market: selection.market,
          odds: selection.odds,
          stakeMinor: selection.stakeMinor,
          currency: selection.currency ?? 'CNY',
          idempotencyKey: selection.idempotencyKey,
        })
        if (!result.ok) {
          toast.show({
            // message 为 i18n key（03 §6.3）；限额类文案需要带入上限金额。
            message: t(result.message ?? 'bet.error.submit', {
              max: formatMoney(
                selection.limitMaxMinor ?? DEFAULT_MAX_STAKE_MINOR,
                selection.currency ?? 'CNY',
              ),
            }),
            type: 'error',
          })
          return
        }
        // 已接受的注单立即移除；后续失败重试时不会再次提交。
        remove(selection.id)
        if (result.betId) {
          placed.push({
            betId: result.betId,
            tableName: selection.tableName,
            market: selection.market,
            odds: selection.odds,
            stakeMinor: selection.stakeMinor,
            currency: selection.currency ?? 'CNY',
          })
        }
      }
      placed.forEach((input) => track(input))
      toast.show({ message: t('bet.success'), type: 'success' })
      setOpen(false)
    } catch {
      toast.show({ message: t('bet.error.submit'), type: 'error' })
    } finally {
      setSubmitting(false)
    }
  }

  const disabled = submitting || invalid || locked
  const dockBottom = immersive
    ? 'bottom-0 pb-[env(safe-area-inset-bottom)]'
    : 'bottom-[calc(50px+env(safe-area-inset-bottom))]'
  const desktopDockPosition = 'desktop:right-6 desktop:bottom-[calc(env(safe-area-inset-bottom)+1.5rem)] desktop:left-auto desktop:w-96 desktop:rounded-card desktop:border desktop:border-separator desktop:shadow-xl'

  const handleRemove = (id: string) => {
    remove(id)
    if (count <= 1) setOpen(false)
  }

  return (
    <>
      <BetResultTracker className={trackerClassName} />
      <div
        className={`fixed inset-x-0 z-30 border-t-[0.5px] border-separator bg-surface-2 ${dockBottom} ${desktopDockPosition}`}
      >
        <div className="mx-auto flex min-h-[72px] max-w-md items-center justify-between gap-3 px-4 py-2">
          <div className="min-w-0">
            <div className="truncate text-[13px] leading-[18px] text-ink-2">
              {t('bet.selectedCount', { count })}
            </div>
            <div className="font-num text-[17px] leading-[22px] font-semibold text-ink tabular-nums">
              {totalLabel}
            </div>
          </div>
          <button
            type="button"
            onClick={() => setOpen(true)}
            aria-haspopup="dialog"
            aria-expanded={open}
            className="h-11 shrink-0 rounded-control bg-accent px-4 text-[17px] font-medium text-white active:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            {t('bet.confirmAction')}
          </button>
        </div>
      </div>

      <Sheet
        open={open}
        onClose={() => {
          if (!submitting) setOpen(false)
        }}
        title={t('bet.sheetTitle')}
        footer={
          <div className="space-y-2">
            <div className="flex items-center justify-between text-[15px]">
              <span className="text-ink-2">{t('bet.total')}</span>
              <span className="font-num font-semibold text-ink tabular-nums">{totalLabel}</span>
            </div>
            <div className="flex items-center justify-between text-[13px]">
              <span className="text-ink-2">{t('bet.potentialWin')}</span>
              <span className="font-num text-success-text tabular-nums">
                {formatMoney(potentialWin, currency)}
              </span>
            </div>
            {locked ? (
              <p className="text-center text-[13px] leading-[18px] text-warning-text">
                {t('table.locked')}
              </p>
            ) : null}
            <button
              type="button"
              disabled={disabled}
              onClick={() => void handleSubmit()}
              className="mt-1 h-12 w-full rounded-control bg-accent text-[17px] font-semibold text-white transition-opacity active:opacity-80 disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              {submitting ? t('bet.submitting') : t('bet.confirm', { amount: totalLabel })}
            </button>
          </div>
        }
      >
        <ul className="[&>li+li]:border-t-[0.5px] [&>li+li]:border-separator">
          {selections.map((selection) => (
            <SelectionRow
              key={selection.id}
              selection={selection}
              onRemove={handleRemove}
              disabled={submitting}
            />
          ))}
        </ul>
      </Sheet>
    </>
  )
}
