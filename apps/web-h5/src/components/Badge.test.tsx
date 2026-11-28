import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { Badge } from './Badge'

afterEach(cleanup)

describe('Badge', () => {
  it('计数超过 99 时显示 99+', () => {
    const { rerender } = render(<Badge count={120} />)
    expect(screen.getByText('99+')).toBeInTheDocument()

    rerender(<Badge count={8} />)
    expect(screen.getByText('8')).toBeInTheDocument()
  })

  it('dot 模式渲染红点，count 为 0 且非 dot 时不渲染', () => {
    const { container, rerender } = render(<Badge dot />)
    const dot = container.firstElementChild as HTMLElement
    expect(dot).toHaveAttribute('aria-hidden', 'true')
    expect(dot.className).toContain('rounded-pill')

    rerender(<Badge count={0} />)
    expect(container.firstElementChild).toBeNull()
  })
})
