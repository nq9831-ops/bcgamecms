import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider, useToast } from './Toast'

function Consumer() {
  const { show } = useToast()
  return (
    <div>
      <button type="button" onClick={() => show({ message: '已保存', type: 'success' })}>
        成功提示
      </button>
      <button type="button" onClick={() => show({ message: '网络不稳定' })}>
        信息提示
      </button>
      <button type="button" onClick={() => show({ message: '提交失败', type: 'error' })}>
        错误提示
      </button>
    </div>
  )
}

function renderToast() {
  return render(
    <ToastProvider>
      <Consumer />
    </ToastProvider>,
  )
}

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

describe('Toast', () => {
  it('展示消息于 aria-live 区域，并在 3 秒后自动消失', () => {
    renderToast()

    fireEvent.click(screen.getByRole('button', { name: '成功提示' }))
    const message = screen.getByText('已保存')
    expect(message).toBeInTheDocument()
    expect(message.closest('[aria-live="polite"]')).not.toBeNull()

    act(() => {
      vi.advanceTimersByTime(2999)
    })
    expect(screen.getByText('已保存')).toBeInTheDocument()

    act(() => {
      vi.advanceTimersByTime(1)
    })
    expect(screen.queryByText('已保存')).not.toBeInTheDocument()
  })

  it('错误 Toast 使用 alert/assertive，普通提示保持 polite', () => {
    renderToast()

    fireEvent.click(screen.getByRole('button', { name: '错误提示' }))
    const error = screen.getByText('提交失败').closest('[role="alert"]')
    expect(error).not.toBeNull()
    expect(error).toHaveAttribute('aria-live', 'assertive')

    fireEvent.click(screen.getByRole('button', { name: '成功提示' }))
    expect(screen.getByText('已保存').closest('[aria-live="polite"]')).not.toBeNull()
  })

  it('同一时间只显示最新一条，并重置计时', () => {
    renderToast()

    fireEvent.click(screen.getByRole('button', { name: '信息提示' }))
    expect(screen.getByText('网络不稳定')).toBeInTheDocument()

    act(() => {
      vi.advanceTimersByTime(2000)
    })
    fireEvent.click(screen.getByRole('button', { name: '错误提示' }))

    expect(screen.queryByText('网络不稳定')).not.toBeInTheDocument()
    expect(screen.getByText('提交失败')).toBeInTheDocument()

    act(() => {
      vi.advanceTimersByTime(2999)
    })
    expect(screen.getByText('提交失败')).toBeInTheDocument()

    act(() => {
      vi.advanceTimersByTime(1)
    })
    expect(screen.queryByText('提交失败')).not.toBeInTheDocument()
  })
})
