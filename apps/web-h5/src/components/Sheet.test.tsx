import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Sheet } from './Sheet'

afterEach(cleanup)

describe('Sheet', () => {
  it('打开时渲染对话框、标题、内容和 footer，并聚焦面板', () => {
    render(
      <Sheet
        open
        onClose={vi.fn()}
        title="选择金额"
        footer={
          <button type="button" className="text-accent">
            确认
          </button>
        }
      >
        <p>面板内容</p>
      </Sheet>,
    )

    const dialog = screen.getByRole('dialog', { name: '选择金额' })
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(screen.getByText('面板内容')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '确认' })).toBeInTheDocument()
    expect(dialog).toHaveFocus()
  })

  it('点击遮罩与按 Esc 都会触发 onClose', () => {
    const onClose = vi.fn()
    render(
      <Sheet open onClose={onClose} title="设置">
        <p>内容</p>
      </Sheet>,
    )

    fireEvent.click(screen.getByTestId('sheet-backdrop'))
    expect(onClose).toHaveBeenCalledTimes(1)

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(2)
  })

  it('open 为 false 时不渲染对话框', () => {
    const { rerender } = render(
      <Sheet open onClose={vi.fn()} title="设置">
        <p>内容</p>
      </Sheet>,
    )
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    rerender(
      <Sheet open={false} onClose={vi.fn()} title="设置">
        <p>内容</p>
      </Sheet>,
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByText('内容')).not.toBeInTheDocument()
  })
})
