import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { Progress } from './Progress'

afterEach(cleanup)

describe('Progress', () => {
  it('暴露 role=progressbar 与 aria-valuenow', () => {
    render(<Progress value={42} label="打码进度" />)

    const bar = screen.getByRole('progressbar', { name: '打码进度' })
    expect(bar).toHaveAttribute('aria-valuenow', '42')
    expect(bar).toHaveAttribute('aria-valuemin', '0')
    expect(bar).toHaveAttribute('aria-valuemax', '100')
    expect(screen.getByText('42%')).toBeInTheDocument()
  })

  it('可提供读屏用的示例进度文本', () => {
    render(<Progress value={62} label="打码进度" valueText="示例进度 62%" />)
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuetext', '示例进度 62%')
  })

  it('越界值收敛到 0–100', () => {
    const { rerender } = render(<Progress value={150} />)
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '100')

    rerender(<Progress value={-10} />)
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '0')
  })
})
