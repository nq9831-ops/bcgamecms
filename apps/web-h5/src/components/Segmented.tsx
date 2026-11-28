import { useRef } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'

export type SegmentedOption = {
  value: string
  label: ReactNode
}

export type SegmentedProps = {
  options: SegmentedOption[]
  value: string
  onChange: (value: string) => void
  ariaLabel?: string
}

/**
 * iOS 分段控件：高 32 的胶囊容器 + 选中项白底轻阴影。
 * 单选语义（radiogroup/radio），支持左右（及上下）方向键循环切换。
 */
export function Segmented({ options, value, onChange, ariaLabel }: SegmentedProps) {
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
    if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
      event.preventDefault()
      move(1)
    } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
      event.preventDefault()
      move(-1)
    }
  }

  return (
    <div
      role="radiogroup"
      aria-label={ariaLabel}
      onKeyDown={handleKeyDown}
      className="flex h-8 items-center rounded-pill bg-surface-2 p-[2px]"
    >
      {options.map((option, index) => {
        const checked = option.value === value
        return (
          <button
            key={option.value}
            ref={(element) => {
              buttonRefs.current[index] = element
            }}
            type="button"
            role="radio"
            aria-checked={checked}
            tabIndex={checked || (!hasSelected && index === 0) ? 0 : -1}
            onClick={() => onChange(option.value)}
            className={`h-full flex-1 truncate rounded-pill px-3 text-[13px] font-medium leading-none transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              checked ? 'bg-surface text-ink shadow-sm' : 'text-ink-2 hover:text-ink'
            }`}
          >
            {option.label}
          </button>
        )
      })}
    </div>
  )
}
