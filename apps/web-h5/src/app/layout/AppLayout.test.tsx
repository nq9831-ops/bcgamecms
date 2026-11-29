import { act, cleanup, screen } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderWithProviders } from '../../test/render'
import { AppLayout } from './AppLayout'

function setViewport(width: number, height: number) {
  vi.stubGlobal('innerWidth', width)
  vi.stubGlobal('innerHeight', height)
}

function renderLayout(route = '/') {
  return renderWithProviders(
    <Routes>
      <Route element={<AppLayout />}>
        <Route path="/" element={<h1>Lobby content</h1>} />
        <Route path="/table/:id" element={<h1>Table content</h1>} />
      </Route>
    </Routes>,
    { route },
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('responsive application shell', () => {
  it('uses bottom navigation on phones and keeps the safe-area spacing', () => {
    setViewport(390, 844)
    const { container } = renderLayout()

    expect(container.firstElementChild).toHaveAttribute('data-layout', 'phone')
    expect(screen.getByRole('navigation', { name: '主导航' })).toHaveClass('bottom-0')
    expect(screen.getByRole('main')).toHaveClass('pb-[calc(50px+env(safe-area-inset-bottom)+16px)]')
  })

  it('widens tablet content while retaining bottom navigation', () => {
    setViewport(768, 1024)
    const { container } = renderLayout()

    expect(container.firstElementChild).toHaveAttribute('data-layout', 'tablet')
    expect(screen.getByRole('navigation', { name: '主导航' })).toHaveClass('bottom-0')
    expect(screen.getByRole('main')).toHaveClass('max-w-4xl')
  })

  it('switches to side navigation and a constrained content column on desktop', () => {
    setViewport(1366, 768)
    const { container } = renderLayout()

    expect(container.firstElementChild).toHaveAttribute('data-layout', 'desktop')
    expect(screen.getByRole('navigation', { name: '主导航' })).toHaveClass('w-60')
    expect(screen.getByRole('main')).toHaveClass('max-w-7xl')
    expect(container.firstElementChild).toHaveClass('grid')
    expect(container.querySelector('.bottom-0')).not.toBeInTheDocument()
  })

  it('updates navigation placement when the viewport crosses the desktop breakpoint', () => {
    setViewport(768, 1024)
    renderLayout()

    act(() => {
      setViewport(1200, 800)
      window.dispatchEvent(new Event('resize'))
    })

    expect(screen.getByRole('navigation', { name: '主导航' })).toHaveClass('w-60')
  })

  it('keeps live tables immersive without persistent navigation', () => {
    setViewport(1440, 900)
    renderLayout('/table/baccarat-01')

    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
    expect(screen.queryByRole('banner')).not.toBeInTheDocument()
    expect(screen.getByRole('main')).not.toHaveClass('px-4')
    expect(screen.getByRole('main').parentElement?.parentElement).not.toHaveClass('grid')
  })
})
