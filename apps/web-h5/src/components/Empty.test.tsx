import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Empty } from './Empty'

afterEach(cleanup)

describe('Empty', () => {
  it('渲染标题、说明，并在有动作时提供真实按钮', () => {
    const onAction = vi.fn()
    render(
      <Empty
        title="暂无注单"
        description="下注后可以在这里查看记录"
        actionLabel="去投注"
        onAction={onAction}
      />,
    )

    expect(screen.getByText('暂无注单')).toBeInTheDocument()
    expect(screen.getByText('下注后可以在这里查看记录')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '去投注' }))
    expect(onAction).toHaveBeenCalledTimes(1)
  })

  it('没有动作时不渲染按钮，search/error 变体带内联 SVG', () => {
    const { container, rerender } = render(<Empty title="没有结果" variant="search" />)
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    const icon = container.querySelector('svg')
    expect(icon).not.toBeNull()
    expect(icon).toHaveAttribute('aria-hidden', 'true')

    rerender(<Empty title="加载失败" variant="error" description="请稍后重试" />)
    expect(screen.getByRole('alert')).toHaveTextContent('加载失败')
  })
})
