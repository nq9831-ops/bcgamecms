import { useRef } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'

export type TabsOption = {
  value: string
  label: ReactNode
}

export type TabsProps = {
  options: TabsOption[]
  value: string
  onChange: (value: string) => void
  variant?: 'underline' | 'pill'
}

/**
 * 标签页：underline（下划线）/ pill（胶囊）两种变体。
 * 移动端可横向滚动，方向键在标签间移动。
 */
export function Tabs({ options, value, onChange, variant = 'underline' }: TabsProps) {
  const buttonRefs = useRef<Array<HTMLButtonElement | null>>([])
  const hasSelected = options.some((option) => option.value === value)

  const move = (direction: 1 | -1) => {
    if (options.length === 0) return
    const currentIndex = options.findIndex((option) => option.value === value)
    const baseIndex = currentIndex === -1 ? 0 : currentIndex
    const nextIndex = (baseIndex + direction + options.length) % options.length
    const next = options[nextIndex]
    if (!next) return
    onChange(next.value)
    buttonRefs.current[nextIndex]?.focus()
  }

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'ArrowRight') {
      event.preventDefault()
      move(1)
    } else if (event.key === 'ArrowLeft') {
      event.preventDefault()
      move(-1)
    }
  }

  return (
    <div className="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
      <div
        role="tablist"
        onKeyDown={handleKeyDown}
        className={
          variant === 'underline'
            ? 'flex min-w-max border-b-[0.5px] border-separator'
            : 'flex min-w-max gap-2 py-1'
        }
      >
        {options.map((option, index) => {
          const selected = option.value === value
          const variantClass =
            variant === 'underline'
              ? `relative h-11 px-3 text-[15px] ${
                  selected ? 'font-semibold text-ink' : 'text-ink-2 hover:text-ink'
                }`
              : `h-8 rounded-pill px-3 text-[15px] ${
                  selected
                    ? 'bg-surface-2 font-semibold text-ink'
                    : 'text-ink-2 hover:bg-surface-2/60'
                }`
          return (
            <button
              key={option.value}
              ref={(element) => {
                buttonRefs.current[index] = element
              }}
              type="button"
              role="tab"
              aria-selected={selected}
              tabIndex={selected || (!hasSelected && index === 0) ? 0 : -1}
              onClick={() => onChange(option.value)}
              className={`shrink-0 whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${variantClass}`}
            >
              {option.label}
              {variant === 'underline' && selected ? (
                <span
                  aria-hidden="true"
                  className="absolute inset-x-2 bottom-0 h-[2px] rounded-pill bg-accent"
                />
              ) : null}
            </button>
          )
        })}
      </div>
    </div>
  )
}
