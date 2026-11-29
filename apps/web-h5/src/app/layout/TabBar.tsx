import { NavLink } from 'react-router-dom'
import { t } from '../../lib/i18n'

type TabIconName = 'lobby' | 'wallet' | 'records' | 'promo' | 'profile'

type TabItem = {
  to: string
  labelKey: string
  icon: TabIconName
  end?: boolean
}

const TABS: TabItem[] = [
  { to: '/', labelKey: 'nav.lobby', icon: 'lobby', end: true },
  { to: '/wallet', labelKey: 'nav.wallet', icon: 'wallet' },
  { to: '/records', labelKey: 'nav.records', icon: 'records' },
  { to: '/promo', labelKey: 'nav.promo', icon: 'promo' },
  { to: '/profile', labelKey: 'nav.profile', icon: 'profile' },
]

// 内联 SVG 图标（24px），避免额外图标依赖。
function TabIcon({ name }: { name: TabIconName }) {
  const common = {
    'aria-hidden': true as const,
    viewBox: '0 0 24 24',
    className: 'h-6 w-6',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 1.8,
    strokeLinecap: 'round' as const,
    strokeLinejoin: 'round' as const,
  }

  switch (name) {
    case 'lobby':
      return (
        <svg {...common}>
          <path d="M4 10.5L12 4l8 6.5V20a1 1 0 01-1 1h-4.5v-5.5h-5V21H5a1 1 0 01-1-1z" />
        </svg>
      )
    case 'wallet':
      return (
        <svg {...common}>
          <rect x="3" y="6" width="18" height="13" rx="2.5" />
          <path d="M3 10h18" />
          <circle cx="16.5" cy="14.5" r="1" fill="currentColor" stroke="none" />
        </svg>
      )
    case 'records':
      return (
        <svg {...common}>
          <rect x="5" y="3.5" width="14" height="17" rx="2" />
          <path d="M9 8.5h6M9 12.5h6M9 16.5h4" />
        </svg>
      )
    case 'promo':
      return (
        <svg {...common}>
          <rect x="4" y="9" width="16" height="11" rx="1.5" />
          <path d="M3 6h18v3H3zM12 6v14M12 6c-1.5-3-5.5-3-5.5-.5S9.5 6 12 6zM12 6c1.5-3 5.5-3 5.5-.5S14.5 6 12 6z" />
        </svg>
      )
    case 'profile':
      return (
        <svg {...common}>
          <circle cx="12" cy="8.5" r="3.5" />
          <path d="M5 20c0-3.5 3.1-6 7-6s7 2.5 7 6" />
        </svg>
      )
  }
}

function NavigationLinks({ desktop = false }: { desktop?: boolean }) {
  return TABS.map((tab) => (
    <NavLink
      key={tab.to}
      to={tab.to}
      end={tab.end}
      className={({ isActive }) =>
        desktop
          ? `flex min-h-12 items-center gap-3 rounded-control px-3 text-[15px] font-medium transition-colors focus-visible:outline-2 focus-visible:outline-accent ${
            isActive ? 'bg-accent/10 text-accent' : 'text-ink-2 hover:bg-surface-2 hover:text-ink'
          }`
          : `flex h-[49px] flex-col items-center justify-center gap-0.5 ${
            isActive ? 'text-accent' : 'text-ink-3'
          }`
      }
    >
      <TabIcon name={tab.icon} />
      <span className={desktop ? '' : 'text-[10px] leading-3'}>{t(tab.labelKey)}</span>
    </NavLink>
  ))
}

// 手机底部 TabBar：49px + 安全区，选中用 accent，自动带 aria-current（27 §5.1）。
export function TabBar() {
  return (
    <nav
      aria-label={t('common.tabBar')}
      className="fixed inset-x-0 bottom-0 z-20 border-t border-separator bg-surface pb-[env(safe-area-inset-bottom)]"
    >
      <div className="mx-auto grid h-[49px] max-w-md grid-cols-5">
        <NavigationLinks />
      </div>
    </nav>
  )
}

// 桌面侧栏：≥1200px 常驻，桌台沉浸式路由仍由 AppLayout 隐藏。
export function SideNav() {
  return (
    <nav
      aria-label={t('common.tabBar')}
      className="sticky top-0 z-20 flex h-dvh w-60 flex-col border-r border-separator bg-surface px-4 pt-[max(24px,env(safe-area-inset-top))] pb-[max(24px,env(safe-area-inset-bottom))]"
    >
      <span className="px-3 pb-8 text-[22px] font-bold tracking-tight text-ink">BC Game</span>
      <div className="flex flex-col gap-1">
        <NavigationLinks desktop />
      </div>
    </nav>
  )
}
