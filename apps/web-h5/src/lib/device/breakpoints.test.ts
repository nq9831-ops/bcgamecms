import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { classifyViewport, useViewportLayout } from './breakpoints'

function setViewport(width: number, height: number) {
  vi.stubGlobal('innerWidth', width)
  vi.stubGlobal('innerHeight', height)
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('responsive viewport classification', () => {
  it.each([
    [390, 844, 'phone', false, false],
    [767, 1024, 'phone', false, false],
    [768, 1024, 'tablet', false, false],
    [1024, 768, 'tablet', true, false],
    [1199, 900, 'tablet', true, false],
    [1200, 800, 'desktop', true, false],
    [1366, 768, 'desktop', true, false],
    [1440, 900, 'desktop', true, false],
    [1920, 1080, 'desktop', true, false],
    [844, 390, 'phone', true, true],
  ] as const)(
    'classifies %i×%i as %s',
    (width, height, mode, isLandscape, isCompactLandscape) => {
      expect(classifyViewport(width, height)).toEqual({
        mode,
        isLandscape,
        isCompactLandscape,
      })
    },
  )

  it('updates the active layout when resizing across tablet and desktop boundaries', () => {
    setViewport(390, 844)
    const { result } = renderHook(() => useViewportLayout())

    expect(result.current.mode).toBe('phone')

    act(() => {
      setViewport(768, 1024)
      window.dispatchEvent(new Event('resize'))
    })
    expect(result.current.mode).toBe('tablet')

    act(() => {
      setViewport(1366, 768)
      window.dispatchEvent(new Event('resize'))
    })
    expect(result.current).toMatchObject({ mode: 'desktop', isLandscape: true })

    act(() => {
      setViewport(844, 390)
      window.dispatchEvent(new Event('resize'))
    })
    expect(result.current).toMatchObject({ mode: 'phone', isCompactLandscape: true })
  })
})
