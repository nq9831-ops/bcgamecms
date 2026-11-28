import { cleanup, render } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { Skeleton } from './Skeleton'

afterEach(cleanup)

describe('Skeleton', () => {
  it('text 变体按 lines 渲染占位行并带 pulse 动效', () => {
    const { container } = render(<Skeleton lines={2} />)
    const wrapper = container.firstElementChild as HTMLElement

    expect(wrapper).toHaveAttribute('aria-hidden', 'true')
    expect(wrapper.className).toContain('animate-pulse')
    expect(wrapper.className).toContain('motion-reduce:animate-none')
    expect(wrapper.children).toHaveLength(2)
  })

  it('card 与 row 变体可渲染', () => {
    const { container, rerender } = render(<Skeleton variant="card" />)
    expect(container.querySelector('.aspect-video')).not.toBeNull()

    rerender(<Skeleton variant="row" />)
    expect(container.querySelectorAll('[class*="bg-ink-3/20"]').length).toBeGreaterThanOrEqual(3)
  })
})
