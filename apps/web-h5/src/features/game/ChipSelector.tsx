import { useState } from 'react'
import type { Currency } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { CHIP_AMOUNTS_MINOR } from './constants'

export type ChipSelectorProps = {
  valueMinor: number
  currency: Currency
  limitMinMinor: number
  limitMaxMinor: number
  /** 只影响之后新选择的注额（03 §5.3）。 */
  onChange: (stakeMinor: number) => void
}

type ChipProps = {
  label: string
  selected: boolean
  onClick: () => void
}

function Chip({ label, selected, onClick }: ChipProps) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      onClick={onClick}
      className={`flex h-11 min-w-16 shrink-0 items-center justify-center gap-1 rounded-pill border px-3 text-[15px] font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
        selected
          ? 'border-selected bg-selected/10 text-ink'
          : 'border-separator bg-surface text-ink-2'
      }`}
    >
      {selected ? (
        <span aria-hidden="true" className="h-1.5 w-1.5 rounded-pill bg-selected" />
      ) : null}
      {label}
    </button>
  )
}

/** 筹码选择（10/50/100/500 + 自定义），横滑；不改变已选项（03 §5.3、27 §7.2）。 */
export function ChipSelector({
  valueMinor,
  currency,
  limitMinMinor,
  limitMaxMinor,
  onChange,
}: ChipSelectorProps) {
  const [customOpen, setCustomOpen] = useState(false)
  const [customText, setCustomText] = useState('')
  const [customInvalid, setCustomInvalid] = useState(false)

  const selectedPreset = !customOpen && CHIP_AMOUNTS_MINOR.includes(valueMinor)

  const handleCustomChange = (text: string) => {
    setCustomText(text)
    const major = Number(text.trim())
    if (!text.trim() || !Number.isFinite(major)) {
      setCustomInvalid(true)
      return
    }
    const minor = Math.round(major * 100)
    if (minor < limitMinMinor || minor > limitMaxMinor) {
      setCustomInvalid(true)
      return
    }
    setCustomInvalid(false)
    onChange(minor)
  }

  return (
    <div>
      <div className="flex items-center justify-between">
        <span className="text-[13px] leading-[18px] text-ink-2">{t('table.chip')}</span>
        <span className="font-num text-[15px] font-medium text-ink tabular-nums">
          {formatMoney(valueMinor, currency)}
        </span>
      </div>

      <div className="mt-2 flex gap-2 overflow-x-auto pb-1 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
        {CHIP_AMOUNTS_MINOR.map((amountMinor) => (
          <Chip
            key={amountMinor}
            label={formatMoney(amountMinor, currency)}
            selected={selectedPreset && valueMinor === amountMinor}
            onClick={() => {
              setCustomOpen(false)
              setCustomInvalid(false)
              onChange(amountMinor)
            }}
          />
        ))}
        <Chip
          label={t('table.customAmount')}
          selected={customOpen}
          onClick={() => {
            setCustomOpen((open) => !open)
            setCustomText('')
            setCustomInvalid(false)
          }}
        />
      </div>

      {customOpen ? (
        <div className="mt-2">
          <input
            type="text"
            inputMode="decimal"
            value={customText}
            onChange={(event) => handleCustomChange(event.target.value)}
            aria-label={t('table.customAmount')}
            aria-invalid={customInvalid}
            placeholder={`${limitMinMinor / 100}`}
            className={`h-11 w-40 rounded-control border bg-surface-2 px-3 text-right font-num text-[15px] text-ink tabular-nums focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              customInvalid ? 'border-danger' : 'border-separator'
            }`}
          />
          <p
            className={`mt-1 text-[12px] leading-4 ${
              customInvalid ? 'text-danger-text' : 'text-ink-3'
            }`}
          >
            {customInvalid
              ? t('table.customInvalid')
              : `${formatMoney(limitMinMinor, currency)} – ${formatMoney(limitMaxMinor, currency)}`}
          </p>
        </div>
      ) : (
        <p className="mt-1 text-[12px] leading-4 text-ink-3">{t('table.chipHint')}</p>
      )}
    </div>
  )
}
