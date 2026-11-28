export type SwitchProps = {
  checked: boolean
  onChange: (checked: boolean) => void
  label?: string
  disabled?: boolean
}

/** iOS 风格开关：51×31 轨道 + 27 滑块，按钮命中高度 ≥44。 */
export function Switch({ checked, onChange, label, disabled = false }: SwitchProps) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className="flex min-h-11 min-w-[44px] items-center gap-3 rounded-control text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-40"
    >
      <span
        aria-hidden="true"
        className={`relative inline-flex h-[31px] w-[51px] shrink-0 items-center rounded-pill transition-colors duration-200 motion-reduce:transition-none ${
          checked ? 'bg-success' : 'bg-ink-3/30'
        }`}
      >
        <span
          className={`absolute left-[2px] h-[27px] w-[27px] rounded-full bg-surface shadow transition-transform duration-200 motion-reduce:transition-none ${
            checked ? 'translate-x-[20px]' : 'translate-x-0'
          }`}
        />
      </span>
      {label ? <span className="text-[15px] text-ink">{label}</span> : null}
    </button>
  )
}
