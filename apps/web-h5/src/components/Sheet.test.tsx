import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { BannerCarousel } from '../features/lobby/BannerCarousel'
import { changeLocale } from '../lib/i18n'
import type { Banner } from '../lib/api/types'
import { Sheet } from './Sheet'

afterEach(async () => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  Reflect.deleteProperty(window, 'matchMedia')
  await changeLocale('zh-CN')
})

const banners: Banner[] = [
  { id: 'one', title: 'First promotion', imageUrl: '', link: '/promo' },
  { id: 'two', title: 'Second promotion', imageUrl: '', link: '/promo' },
  { id: 'three', title: 'Third promotion', imageUrl: '', link: '/promo' },
]

function installReducedMotion(initial = false) {
  let reducedMotion = initial
  const listeners = new Set<() => void>()
  const mediaQuery = {
    get matches() {
      return reducedMotion
    },
    addEventListener: (_type: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_type: string, listener: () => void) => listeners.delete(listener),
  }
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    writable: true,
    value: vi.fn(() => mediaQuery),
  })
  return (next: boolean) => {
    reducedMotion = next
    listeners.forEach((listener) => listener())
  }
}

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

  it('将 Tab 和 Shift+Tab 循环限制在对话框内', () => {
    render(
      <Sheet open onClose={vi.fn()} title="设置">
        <button type="button">第一个</button>
        <button type="button" disabled>禁用</button>
        <button type="button">最后一个</button>
      </Sheet>,
    )

    const first = screen.getByRole('button', { name: '第一个' })
    const last = screen.getByRole('button', { name: '最后一个' })
    last.focus()
    fireEvent.keyDown(document, { key: 'Tab' })
    expect(first).toHaveFocus()

    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true })
    expect(last).toHaveFocus()

    first.focus()
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true })
    expect(last).toHaveFocus()
  })

  it('对话框外的焦点被移回面板', () => {
    render(
      <>
        <button type="button">外部按钮</button>
        <Sheet open onClose={vi.fn()} title="设置">
          <button type="button">内部按钮</button>
        </Sheet>
      </>,
    )

    const dialog = screen.getByRole('dialog', { name: '设置' })
    const outside = screen.getByRole('button', { name: '外部按钮' })
    outside.focus()
    fireEvent.focusIn(outside)
    expect(dialog).toHaveFocus()
  })

  it('打开时让 app root 失效，关闭后恢复原状态和触发按钮焦点', () => {
    const root = document.createElement('div')
    root.id = 'root'
    document.body.append(root)
    const trigger = document.createElement('button')
    root.append(trigger)
    trigger.focus()

    try {
      const { rerender } = render(
        <Sheet open onClose={vi.fn()} title="设置">
          <p>内容</p>
        </Sheet>,
      )
      expect(root).toHaveAttribute('inert')

      rerender(
        <Sheet open={false} onClose={vi.fn()} title="设置">
          <p>内容</p>
        </Sheet>,
      )
      expect(root).not.toHaveAttribute('inert')
      expect(trigger).toHaveFocus()
    } finally {
      root.remove()
    }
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

describe('BannerCarousel', () => {
  const renderCarousel = () =>
    render(
      <MemoryRouter>
        <BannerCarousel banners={banners} />
      </MemoryRouter>,
    )

  it('默认自动切换，暂停后停止，继续后恢复', () => {
    vi.useFakeTimers()
    installReducedMotion()
    renderCarousel()
    expect(screen.getByRole('link', { name: 'First promotion' })).toBeInTheDocument()

    act(() => vi.advanceTimersByTime(5000))
    expect(screen.getByRole('link', { name: 'Second promotion' })).toBeInTheDocument()

    const pause = screen.getByRole('button', { name: '暂停轮播' })
    expect(pause).toHaveAttribute('aria-pressed', 'false')
    fireEvent.click(pause)
    act(() => vi.advanceTimersByTime(10000))
    expect(screen.getByRole('link', { name: 'Second promotion' })).toBeInTheDocument()

    const resume = screen.getByRole('button', { name: '继续轮播' })
    expect(resume).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(resume)
    act(() => vi.advanceTimersByTime(5000))
    expect(screen.getByRole('link', { name: 'Third promotion' })).toBeInTheDocument()
  })

  it('prefers-reduced-motion 下不自动切换，用户仍可手动切换', () => {
    vi.useFakeTimers()
    installReducedMotion(true)
    expect(window.matchMedia('(prefers-reduced-motion: reduce)').matches).toBe(true)
    renderCarousel()

    act(() => vi.advanceTimersByTime(10000))
    expect(screen.getByRole('link', { name: 'First promotion' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '第 2 张优惠' }))
    expect(screen.getByRole('link', { name: 'Second promotion' })).toBeInTheDocument()
    act(() => vi.advanceTimersByTime(10000))
    expect(screen.getByRole('link', { name: 'Second promotion' })).toBeInTheDocument()
  })

  it('减少动态偏好开启时立即停止自动切换', () => {
    vi.useFakeTimers()
    const setReducedMotion = installReducedMotion()
    renderCarousel()
    act(() => vi.advanceTimersByTime(1000))

    act(() => setReducedMotion(true))
    act(() => vi.advanceTimersByTime(10000))
    expect(screen.getByRole('link', { name: 'First promotion' })).toBeInTheDocument()
  })

  it('暂停按钮标签随语言切换', async () => {
    vi.useFakeTimers()
    installReducedMotion()
    await changeLocale('en-US')
    renderCarousel()
    fireEvent.click(screen.getByRole('button', { name: 'Pause carousel' }))
    expect(screen.getByRole('button', { name: 'Resume carousel' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
  })
})
