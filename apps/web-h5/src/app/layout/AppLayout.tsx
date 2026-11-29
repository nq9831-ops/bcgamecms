import { Outlet, useLocation } from 'react-router-dom'
import { BetSlipDock } from '../../features/betslip/BetSlipDock'
import { useViewportLayout } from '../../lib/device/breakpoints'
import { SideNav, TabBar } from './TabBar'
import { TopBar } from './TopBar'

// 真人桌台为沉浸式：隐藏 TopBar / TabBar，内容区无顶/底 padding（03 §3.1）。
const IMMERSIVE_PATTERN = /^\/table\/[^/]+/

export function AppLayout() {
  const { pathname } = useLocation()
  const { mode, isCompactLandscape } = useViewportLayout()
  const immersive = IMMERSIVE_PATTERN.test(pathname)
  const desktop = mode === 'desktop'
  const contentWidth = desktop ? 'max-w-7xl' : mode === 'tablet' ? 'max-w-4xl' : 'max-w-md'

  return (
    <div
      data-layout={mode}
      data-orientation={isCompactLandscape ? 'compact-landscape' : undefined}
      className={`min-h-dvh bg-base text-ink ${desktop && !immersive ? 'lg:grid lg:grid-cols-[15rem_minmax(0,1fr)]' : ''}`}
    >
      {!immersive && desktop && <SideNav />}

      <div className="min-w-0">
        {!immersive && <TopBar mode={mode} />}

        <main
          className={
            immersive
              ? ''
              : `mx-auto ${contentWidth} px-4 pt-4 ${
                desktop
                  ? 'pb-20 lg:px-8'
                  : 'pb-[calc(49px+env(safe-area-inset-bottom)+16px)]'
              }`
          }
        >
          <Outlet />
        </main>
      </div>

      <BetSlipDock />
      {!immersive && !desktop && <TabBar />}
    </div>
  )
}
