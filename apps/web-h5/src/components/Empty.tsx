import { Button } from './Button'

export type EmptyVariant = 'default' | 'search' | 'error'

export type EmptyProps = {
  title: string
  description?: string
  actionLabel?: string
  onAction?: () => void
  variant?: EmptyVariant
}

const iconProps = {
  viewBox: '0 0 48 48',
  fill: 'none',
  stroke: 'currentColor',
  strokeWidth: 1.5,
  strokeLinecap: 'round',
  strokeLinejoin: 'round',
  'aria-hidden': true,
  className: 'h-12 w-12',
} as const

function EmptyIcon({ variant }: { variant: EmptyVariant }) {
  if (variant === 'search') {
    return (
      <svg {...iconProps}>
        <circle cx="21" cy="21" r="12" />
        <path d="m30 30 9 9" />
      </svg>
    )
  }
  if (variant === 'error') {
    return (
      <svg {...iconProps}>
        <circle cx="24" cy="24" r="17" />
        <path d="M24 15v11" />
        <path d="M24 32h.01" />
      </svg>
    )
  }
  return (
    <svg {...iconProps}>
      <path d="M8 13a5 5 0 0 1 5-5h22a5 5 0 0 1 5 5v22a5 5 0 0 1-5 5H13a5 5 0 0 1-5-5z" />
      <path d="M8 28h8.5l2.5 4h10l2.5-4H40" />
    </svg>
  )
}

/** 空态：图标 + 标题 + 可选说明与一个真实按钮动作。 */
export function Empty({ title, description, actionLabel, onAction, variant = 'default' }: EmptyProps) {
  return (
    <div role={variant === 'error' ? 'alert' : undefined} className="flex flex-col items-center px-6 py-10 text-center">
      <div className="text-ink-3">
        <EmptyIcon variant={variant} />
      </div>
      <p className="mt-3 text-[17px] font-semibold text-ink">{title}</p>
      {description ? (
        <p className="mt-1 max-w-[280px] text-[15px] leading-[21px] text-ink-2">{description}</p>
      ) : null}
      {actionLabel && onAction ? (
        <div className="mt-4">
          <Button onClick={onAction}>{actionLabel}</Button>
        </div>
      ) : null}
    </div>
  )
}
