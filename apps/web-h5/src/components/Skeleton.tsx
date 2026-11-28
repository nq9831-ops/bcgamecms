export type SkeletonVariant = 'text' | 'card' | 'row'

export type SkeletonProps = {
  variant?: SkeletonVariant
  lines?: number
  className?: string
}

/**
 * 加载骨架：animate-pulse；prefers-reduced-motion 下改为静态占位。
 * 对读屏隐藏，由调用方提供加载状态文案。
 */
export function Skeleton({ variant = 'text', lines = 3, className = '' }: SkeletonProps) {
  const pulse = 'animate-pulse motion-reduce:animate-none'

  if (variant === 'card') {
    return (
      <div
        aria-hidden="true"
        className={`aspect-video w-full rounded-card bg-ink-3/20 ${pulse} ${className}`}
      />
    )
  }

  if (variant === 'row') {
    return (
      <div aria-hidden="true" className={`flex items-center gap-3 ${pulse} ${className}`}>
        <div className="h-11 w-11 shrink-0 rounded-pill bg-ink-3/20" />
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <div className="h-[14px] w-1/2 rounded-pill bg-ink-3/20" />
          <div className="h-3 w-1/3 rounded-pill bg-ink-3/20" />
        </div>
      </div>
    )
  }

  const lineCount = Math.max(1, Math.floor(lines))
  return (
    <div aria-hidden="true" className={`flex flex-col gap-2 ${pulse} ${className}`}>
      {Array.from({ length: lineCount }, (_, index) => (
        <div
          key={index}
          className={`h-[14px] rounded-pill bg-ink-3/20 ${
            index === lineCount - 1 ? 'w-2/3' : 'w-full'
          }`}
        />
      ))}
    </div>
  )
}
