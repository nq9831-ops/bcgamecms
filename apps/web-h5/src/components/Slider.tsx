export type SliderProps = {
  min: number
  max: number
  step: number
  value: number
  onChange: (value: number) => void
  formatValue?: (value: number) => string
  label?: string
}

/** 原生 range 滑块（自我限额等场景）；accent 令牌着色，格式化值写入 aria-valuetext。 */
export function Slider({ min, max, step, value, onChange, formatValue, label }: SliderProps) {
  const hasHeader = Boolean(label) || Boolean(formatValue)

  return (
    <div className="flex flex-col gap-1">
      {hasHeader ? (
        <div className="flex items-center justify-between gap-3">
          {label ? <span className="text-[13px] text-ink-2">{label}</span> : <span />}
          {formatValue ? (
            <span className="font-num text-[13px] text-ink-2">{formatValue(value)}</span>
          ) : null}
        </div>
      ) : null}
      <input
        type="range"
        min={min}
        max={max}
        step={step}
        value={value}
        aria-label={label}
        aria-valuetext={formatValue ? formatValue(value) : undefined}
        onChange={(event) => onChange(Number(event.currentTarget.value))}
        className="h-11 w-full cursor-pointer [accent-color:var(--accent)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      />
    </div>
  )
}
