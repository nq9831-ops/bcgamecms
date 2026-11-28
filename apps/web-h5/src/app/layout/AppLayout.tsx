import { Outlet, useLocation } from 'react-router-dom'
import { BetSlipDock } from '../../features/betslip/BetSlipDock'
import { TabBar } from './TabBar'
import { TopBar } from './TopBar'

// 真人桌台为沉浸式：隐藏 TopBar / TabBar，内容区无顶/底 padding（03 §3.1）。
const IMMERSIVE_PATTERN = /^\/table\/[^/]+/

export function AppLayout() {
  const { pathname } = useLocation()
  const immersive = IMMERSIVE_PATTERN.test(pathname)

  return (
    <div className="min-h-dvh bg-base text-ink">
      {!immersive && <TopBar />}

      <main
        className={
          immersive
            ? ''
            : 'mx-auto max-w-md px-4 pt-4 pb-[calc(49px+env(safe-area-inset-bottom)+16px)]'
        }
      >
        <Outlet />
      </main>

      <BetSlipDock />
      {!immersive && <TabBar />}
    </div>
  )
}
