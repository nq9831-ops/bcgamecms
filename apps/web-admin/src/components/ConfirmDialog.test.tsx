import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ConfirmDialog } from './ConfirmDialog'

afterEach(() => {
  cleanup()
  document.getElementById('root')?.remove()
})

function Dialog({ busy = false, onCancel }: { busy?: boolean; onCancel: () => void }) {
  return (
    <ConfirmDialog
      title="确认操作"
      description="请核对"
      confirmLabel="确认"
      busy={busy}
      onCancel={onCancel}
      onConfirm={() => undefined}
    >
      <input aria-label="备注" />
    </ConfirmDialog>
  )
}

describe('ConfirmDialog', () => {
  it('初始聚焦取消按钮并把 Tab/Shift+Tab 限制在弹窗内', async () => {
    const user = userEvent.setup()
    render(<div id="root"><button>背景操作</button><Dialog onCancel={() => undefined} /></div>)

    const cancel = screen.getByRole('button', { name: '取消' })
    const input = screen.getByRole('textbox', { name: '备注' })
    const confirm = screen.getByRole('button', { name: '确认' })
    expect(cancel).toHaveFocus()

    await user.tab()
    expect(confirm).toHaveFocus()
    await user.tab()
    expect(input).toHaveFocus()
    await user.tab()
    expect(cancel).toHaveFocus()
    await user.tab({ shift: true })
    expect(input).toHaveFocus()
    await user.tab({ shift: true })
    expect(confirm).toHaveFocus()
  })

  it('Esc 关闭，处理中不关闭', async () => {
    const user = userEvent.setup()
    const onCancel = vi.fn()
    const { rerender } = render(<Dialog onCancel={onCancel} />)

    await user.keyboard('{Escape}')
    expect(onCancel).toHaveBeenCalledTimes(1)

    rerender(<Dialog busy onCancel={onCancel} />)
    await user.keyboard('{Escape}')
    expect(onCancel).toHaveBeenCalledTimes(1)
  })

  it('关闭后还原打开前焦点', () => {
    const { rerender } = render(<div id="root"><button>打开确认</button></div>)
    const trigger = screen.getByRole('button', { name: '打开确认' })
    trigger.focus()

    rerender(<div id="root"><button>打开确认</button><Dialog onCancel={() => undefined} /></div>)
    expect(screen.getByRole('button', { name: '取消' })).toHaveFocus()

    rerender(<div id="root"><button>打开确认</button></div>)
    expect(trigger).toHaveFocus()
  })

  it('打开时隔离背景，点击遮罩关闭', () => {
    const onCancel = vi.fn()
    const { container } = render(<div id="root"><button>背景操作</button><Dialog onCancel={onCancel} /></div>)
    const root = container.querySelector('#root')
    expect(root).toHaveAttribute('inert')
    expect(root).toHaveAttribute('aria-hidden', 'true')

    fireEvent.mouseDown(screen.getByRole('dialog').parentElement!)
    expect(onCancel).toHaveBeenCalledTimes(1)
  })
})
