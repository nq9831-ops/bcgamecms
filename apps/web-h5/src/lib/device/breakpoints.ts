import { useSyncExternalStore } from 'react'

export type LayoutMode = 'phone' | 'tablet' | 'desktop'

export type ViewportLayout = Readonly<{
  mode: LayoutMode
  isLandscape: boolean
  isCompactLandscape: boolean
}>

export const RESPONSIVE_BREAKPOINTS = {
  tablet: 768,
  desktop: 1200,
} as const

const PHONE_PORTRAIT: ViewportLayout = {
  mode: 'phone',
  isLandscape: false,
  isCompactLandscape: false,
}

let cachedWidth = -1
let cachedHeight = -1
let cachedLayout = PHONE_PORTRAIT

export function classifyViewport(width: number, height: number): ViewportLayout {
  const isLandscape = width > height
  const shortSide = Math.min(width, height)
  // Large phones report landscape CSS widths above 768px; keep their phone navigation.
  const isCompactLandscape = isLandscape
    && shortSide < RESPONSIVE_BREAKPOINTS.tablet
    && width < 1024
  const mode: LayoutMode = isCompactLandscape
    ? 'phone'
    : width >= RESPONSIVE_BREAKPOINTS.desktop
      ? 'desktop'
      : width >= RESPONSIVE_BREAKPOINTS.tablet
        ? 'tablet'
        : 'phone'

  return { mode, isLandscape, isCompactLandscape }
}

function getSnapshot(): ViewportLayout {
  const width = window.innerWidth
  const height = window.innerHeight
  if (width === cachedWidth && height === cachedHeight) return cachedLayout

  cachedWidth = width
  cachedHeight = height
  cachedLayout = classifyViewport(width, height)
  return cachedLayout
}

function getServerSnapshot(): ViewportLayout {
  return PHONE_PORTRAIT
}

function subscribe(onStoreChange: () => void): () => void {
  window.addEventListener('resize', onStoreChange)
  return () => window.removeEventListener('resize', onStoreChange)
}

export function useViewportLayout(): ViewportLayout {
  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)
}
