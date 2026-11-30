import { useQuery } from '@tanstack/react-query'
import { useLocation, useNavigate } from 'react-router-dom'
import { BalancePill } from '../../components/BalancePill'
import { api } from '../../lib/api'
import type { LayoutMode } from '../../lib/device/breakpoints'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'

// 一级页（TabBar 五项所在页）不显示返回按钮。
const PRIMARY_PATHS = new Set(['/', '/wallet', '/records', '/promo', '/profile'])

const TITLE_RULES: Array<{ pattern: RegExp; key: string }> = [
  { pattern: /^\/$/, key: 'page.lobby' },
  { pattern: /^\/search$/, key: 'page.search' },
  { pattern: /^\/game\/[^/]+$/, key: 'page.gameDetail' },
  { pattern: /^\/table\/[^/]+$/, key: 'page.table' },
  { pattern: /^\/wallet$/, key: 'page.wallet' },
  { pattern: /^\/wallet\/deposit$/, key: 'page.deposit' },
  { pattern: /^\/wallet\/withdraw$/, key: 'page.withdraw' },
  { pattern: /^\/wallet\/payees$/, key: 'page.payees' },
  { pattern: /^\/records$/, key: 'page.records' },
  { pattern: /^\/promo$/, key: 'page.promo' },
  { pattern: /^\/profile$/, key: 'page.profile' },
  { pattern: /^\/kyc$/, key: 'page.kyc' },
  { pattern: /^\/security$/, key: 'page.security' },
  { pattern: /^\/agent$/, key: 'page.agent' },
]

function normalizePath(pathname: string): string {
  const trimmed = pathname.replace(/\/+$/, '')
  return trimmed === '' ? '/' : trimmed
}

function titleKeyFor(pathname: string): string {
  const path = normalizePath(pathname)
  for (const rule of TITLE_RULES) {
    if (rule.pattern.test(path)) return rule.key
  }
  return 'page.notFound'
}

function BackIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      className="h-6 w-6"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M15 5l-7 7 7 7" />
    </svg>
  )
}

function PersonIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      className="h-4 w-4"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <circle cx="12" cy="8" r="3.5" />
      <path d="M5 20c0-3.5 3.1-6 7-6s7 2.5 7 6" />
    </svg>
  )
}

// 顶部导航栏：手机 56px / 桌面 64px 吸顶，非一级页显示返回，右侧为余额与头像入口。
export function TopBar({ mode = 'phone' }: { mode?: LayoutMode }) {
  const location = useLocation()
  const navigate = useNavigate()
  const summaryQuery = useQuery({
    queryKey: ['wallet', 'summary'],
    queryFn: api.wallet.getSummary,
  })
  const summary = summaryQuery.data
  const isPrimary = PRIMARY_PATHS.has(normalizePath(location.pathname))

  const goBack = () => {
    // 直接落地（新标签打开）时无历史可退，回大厅。
    if (location.key === 'default') {
      navigate('/', { replace: true })
    } else {
      navigate(-1)
    }
  }

  return (
    <header className="sticky top-0 z-20 border-b border-separator bg-base pt-[env(safe-area-inset-top)]">
      <div
        className={`mx-auto grid h-14 grid-cols-[2.75rem_1fr_auto] items-center gap-1 px-2 desktop:h-16 desktop:grid-cols-[2.75rem_minmax(0,1fr)_auto] desktop:px-8 ${
          mode === 'desktop' ? 'max-w-7xl' : mode === 'tablet' ? 'max-w-4xl' : 'max-w-md'
        }`}
      >
        <div>
          {!isPrimary && (
            <button
              type="button"
              onClick={goBack}
              aria-label={t('common.back')}
              className="flex h-11 w-11 items-center justify-center text-accent active:opacity-60 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              <BackIcon />
            </button>
          )}
        </div>

        <div className={`truncate text-[17px] font-semibold text-ink desktop:text-left desktop:text-[20px] ${mode === 'desktop' ? 'text-left' : 'text-center'}`}>
          {t(titleKeyFor(location.pathname))}
        </div>

        <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => navigate('/wallet')}
              aria-label={
                summary
                  ? `${t('wallet.title')} ${formatMoney(summary.availableMinor, summary.currency)}`
                  : t('wallet.title')
              }
              className="flex h-11 items-center focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
            {summary ? (
              <BalancePill amountMinor={summary.availableMinor} currency={summary.currency} />
            ) : (
              <span className="flex items-center rounded-pill bg-surface-2 px-3 py-1.5 font-num text-[15px] font-medium text-ink">
                —
              </span>
            )}
          </button>

          <button
            type="button"
            onClick={() => navigate('/profile')}
            aria-label={t('page.profile')}
            className="flex h-11 w-11 items-center justify-center focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <span className="flex h-7 w-7 items-center justify-center rounded-pill bg-surface-2 text-ink-2">
              <PersonIcon />
            </span>
          </button>
        </div>
      </div>
    </header>
  )
}
