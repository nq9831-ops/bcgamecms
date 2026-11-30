export type ProgressProps = {
  /** 0–100，超出范围自动收敛 */
  value: number
  label?: string
  valueText?: string
  className?: string
}

/** 进度条：6px 轨道，accent 填充；role=progressbar 暴露当前值。 */
export function Progress({ value, label, valueText, className = '' }: ProgressProps) {
  const clamped = Number.isFinite(value) ? Math.min(100, Math.max(0, value)) : 0

  return (
    <div className={className}>
      {label ? (
        <div className="mb-1.5 flex items-center justify-between">
          <span className="text-[13px] text-ink-2">{label}</span>
          <span className="font-num text-[13px] text-ink-2">{clamped}%</span>
        </div>
      ) : null}
      <div
        role="progressbar"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={clamped}
        aria-valuetext={valueText}
        className="h-[6px] overflow-hidden rounded-pill bg-ink-3/20"
      >
        <div
          className="h-full rounded-pill bg-accent transition-[width] duration-300 motion-reduce:transition-none"
          style={{ width: `${clamped}%` }}
        />
      </div>
    </div>
  )
}
