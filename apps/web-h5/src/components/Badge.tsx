export type BadgeProps = {
  count?: number
  dot?: boolean
  className?: string
}

/** 计数角标（99+ 封顶）或红点；无有效内容时不渲染。 */
export function Badge({ count, dot = false, className = '' }: BadgeProps) {
  if (dot) {
    return (
      <span
        aria-hidden="true"
        className={`inline-block h-2 w-2 rounded-pill bg-danger ${className}`}
      />
    )
  }

  if (count === undefined || count <= 0) return null

  const display = count > 99 ? '99+' : String(count)

  return (
    <span
      className={`inline-flex h-[18px] min-w-[18px] items-center justify-center rounded-pill bg-danger/15 px-1.5 font-num text-[11px] font-semibold leading-none text-danger-text ${className}`}
    >
      {display}
    </span>
  )
}
