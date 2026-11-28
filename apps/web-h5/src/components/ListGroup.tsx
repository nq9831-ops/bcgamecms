import type { ReactNode } from 'react'

export type ListGroupProps = {
  children: ReactNode
  header?: string
}

export type ListRowProps = {
  title: string
  subtitle?: string
  value?: string
  chevron?: boolean
  icon?: ReactNode
  onClick?: () => void
}

/** iOS Inset Grouped 分组列表容器：卡片 + 行间 0.5px 分隔线。 */
export function ListGroup({ children, header }: ListGroupProps) {
  return (
    <div className="overflow-hidden rounded-card bg-surface">
      {header ? (
        <div className="px-4 pb-1.5 pt-3 text-[13px] text-ink-3">{header}</div>
      ) : null}
      <div className="[&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">{children}</div>
    </div>
  )
}

/** 列表行：有 onClick 时渲染真实 button，否则为纯展示 div；行高 ≥44。 */
export function ListRow({
  title,
  subtitle,
  value,
  chevron = false,
  icon,
  onClick,
}: ListRowProps) {
  const content = (
    <>
      {icon ? <span className="flex shrink-0 items-center justify-center text-ink-3">{icon}</span> : null}
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-[17px] leading-[22px] text-ink">{title}</span>
        {subtitle ? (
          <span className="truncate text-[13px] leading-[18px] text-ink-2">{subtitle}</span>
        ) : null}
      </span>
      {value ? <span className="shrink-0 text-[15px] text-ink-2">{value}</span> : null}
      {chevron ? (
        <svg
          aria-hidden="true"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth={2}
          strokeLinecap="round"
          strokeLinejoin="round"
          className="h-4 w-4 shrink-0 text-ink-3"
        >
          <path d="m9 5 7 7-7 7" />
        </svg>
      ) : null}
    </>
  )

  const baseClass = 'flex min-h-11 w-full items-center gap-3 px-4 py-2.5 text-left'

  if (onClick) {
    return (
      <button
        type="button"
        onClick={onClick}
        className={`${baseClass} transition-colors hover:bg-base focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent`}
      >
        {content}
      </button>
    )
  }

  return <div className={baseClass}>{content}</div>
}
