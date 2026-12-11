import { useQuery } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { Empty } from '../../components/Empty'
import { Segmented } from '../../components/Segmented'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { shouldUseCmsBanners } from './bannerSource'
import { bannersFromDeliveryItems } from './cmsBanner'
import { BannerCarousel } from './BannerCarousel'
import { GameCard } from './GameCard'

type QuickIconName = 'deposit' | 'withdraw' | 'promo' | 'support'

function QuickIcon({ name }: { name: QuickIconName }) {
  const common = {
    'aria-hidden': true as const,
    viewBox: '0 0 24 24',
    className: 'h-5 w-5',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 1.8,
    strokeLinecap: 'round' as const,
    strokeLinejoin: 'round' as const,
  }

  switch (name) {
    case 'deposit':
      return (
        <svg {...common}>
          <rect x="3" y="6" width="18" height="13" rx="2.5" />
          <path d="M3 10h18M12 12.5v4M10 14.5h4" />
        </svg>
      )
    case 'withdraw':
      return (
        <svg {...common}>
          <rect x="3" y="6" width="18" height="13" rx="2.5" />
          <path d="M3 10h18M12 12.5v4M10 16.5h4" />
        </svg>
      )
    case 'promo':
      return (
        <svg {...common}>
          <rect x="4" y="9" width="16" height="11" rx="1.5" />
          <path d="M3 6h18v3H3zM12 6v14" />
        </svg>
      )
    case 'support':
      return (
        <svg {...common}>
          <path d="M5 12a7 7 0 0 1 14 0v4a2.5 2.5 0 0 1-2.5 2.5H15V13h4" />
          <path d="M5 12v4a2.5 2.5 0 0 0 2.5 2.5H9V13H5" />
        </svg>
      )
  }
}

function QuickLink({ to, label, icon }: { to: string; label: string; icon: QuickIconName }) {
  return (
    <Link
      to={to}
      className="flex min-h-16 flex-col items-center justify-center gap-1 rounded-card text-ink-2 transition-colors active:bg-surface-2 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
    >
      <span className="flex h-9 w-9 items-center justify-center rounded-pill bg-surface-2 text-accent-text">
        <QuickIcon name={icon} />
      </span>
      <span className="text-[12px] leading-4">{label}</span>
    </Link>
  )
}

function QuickButton({
  label,
  icon,
  onClick,
}: {
  label: string
  icon: QuickIconName
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className="flex min-h-16 flex-col items-center justify-center gap-1 rounded-card text-ink-2 transition-colors active:bg-surface-2 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
    >
      <span className="flex h-9 w-9 items-center justify-center rounded-pill bg-surface-2 text-accent-text">
        <QuickIcon name={icon} />
      </span>
      <span className="text-[12px] leading-4">{label}</span>
    </button>
  )
}

function SearchIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      className="h-4 w-4"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
    >
      <circle cx="11" cy="11" r="6.5" />
      <path d="m16 16 4.5 4.5" />
    </svg>
  )
}

const GRID_SKELETON_KEYS = ['sk-1', 'sk-2', 'sk-3', 'sk-4', 'sk-5', 'sk-6']

function GameGridSkeleton() {
  return (
    <div className="grid grid-cols-2 gap-3">
      {GRID_SKELETON_KEYS.map((key) => (
        <div key={key} className="overflow-hidden rounded-card bg-surface">
          <Skeleton variant="card" />
          <div className="px-2.5 pt-2 pb-2.5">
            <Skeleton lines={2} />
          </div>
        </div>
      ))}
    </div>
  )
}

function SectionTitle({ children }: { children: ReactNode }) {
  return <h2 className="text-[20px] leading-[25px] font-semibold text-ink">{children}</h2>
}

/** 游戏大厅（03 §5.1 / 27 §7.1）：Large Title + 搜索 + Banner + 快捷入口 + 分类 + 网格 + 最近。 */
export default function LobbyPage() {
  const toast = useToast()
  const [categoryId, setCategoryId] = useState('all')
  const cmsBanners = shouldUseCmsBanners()

  const bannersQuery = useQuery({
    queryKey: ['lobby', 'banners', cmsBanners ? 'cms' : 'legacy'],
    queryFn: () =>
      cmsBanners
        ? api.lobby.getCmsBanners().then(bannersFromDeliveryItems)
        : api.lobby.getBanners(),
  })
  const categoriesQuery = useQuery({
    queryKey: ['lobby', 'categories'],
    queryFn: api.lobby.listCategories,
  })
  const gamesQuery = useQuery({
    queryKey: ['lobby', 'games', categoryId],
    queryFn: () =>
      api.lobby.listGames(categoryId === 'all' ? {} : { categoryId }),
  })
  const recentQuery = useQuery({
    queryKey: ['lobby', 'recent'],
    queryFn: api.lobby.listRecentGames,
  })

  const categoryOptions = [
    { value: 'all', label: t('lobby.all') },
    ...(categoriesQuery.data ?? []).map((category) => ({
      value: category.id,
      label: category.name,
    })),
  ]
  const games = gamesQuery.data ?? []
  const recentGames = recentQuery.data ?? []

  return (
    <section>
      <div className="tablet:grid tablet:grid-cols-[minmax(0,1fr)_15rem] tablet:gap-6 desktop:gap-8">
        <div className="min-w-0">
          <h1 className="text-[34px] leading-[41px] font-bold text-ink desktop:text-[40px] desktop:leading-[48px]">
            {t('lobby.title')}
          </h1>

          <Link
            to="/search"
            aria-label={t('lobby.search')}
            className="mt-3 flex h-11 items-center gap-2 rounded-pill bg-surface-2 px-4 text-[15px] text-ink-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <SearchIcon />
            <span className="truncate">{t('lobby.search')}</span>
          </Link>

          {bannersQuery.data && bannersQuery.data.length > 0 ? (
            <BannerCarousel banners={bannersQuery.data} />
          ) : null}
        </div>

        <div className="mt-4 grid grid-cols-4 content-start rounded-card bg-surface p-1 tablet:mt-[4.75rem] tablet:grid-cols-2 desktop:p-2">
          <QuickLink to="/wallet/deposit" label={t('lobby.quickDeposit')} icon="deposit" />
          <QuickLink to="/wallet/withdraw" label={t('lobby.quickWithdraw')} icon="withdraw" />
          <QuickLink to="/promo" label={t('lobby.quickPromo')} icon="promo" />
          <QuickButton
            label={t('lobby.quickSupport')}
            icon="support"
            onClick={() => toast.show({ message: t('lobby.supportToast'), type: 'info' })}
          />
        </div>
      </div>

      <div className="mt-5 desktop:grid desktop:grid-cols-[minmax(0,1fr)_18rem] desktop:gap-8">
        <div className="min-w-0">
          {categoriesQuery.isError ? (
            <Empty
              variant="error"
              title={t('lobby.loadError')}
              actionLabel={t('common.retry')}
              onAction={() => void categoriesQuery.refetch()}
            />
          ) : categoriesQuery.data ? (
            <div className="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
              <div className="min-w-[26rem] desktop:min-w-0">
                <Segmented
                  options={categoryOptions}
                  value={categoryId}
                  onChange={setCategoryId}
                  ariaLabel={t('lobby.categories')}
                />
              </div>
            </div>
          ) : (
            <Skeleton lines={1} className="h-8" />
          )}

          <section aria-label={t('lobby.games')} className="mt-4">
            {gamesQuery.isPending ? (
              <GameGridSkeleton />
            ) : gamesQuery.isError ? (
              <Empty
                variant="error"
                title={t('lobby.loadError')}
                actionLabel={t('common.retry')}
                onAction={() => void gamesQuery.refetch()}
              />
            ) : games.length === 0 ? (
              <Empty
                title={t('lobby.empty')}
                actionLabel={t('common.retry')}
                onAction={() => void gamesQuery.refetch()}
              />
            ) : (
              <div className="grid grid-cols-2 gap-3 tablet:grid-cols-3 desktop:grid-cols-4 2xl:grid-cols-5">
                {games.map((game) => (
                  <GameCard key={game.id} game={game} />
                ))}
              </div>
            )}
          </section>
        </div>

        {recentGames.length > 0 ? (
          <aside aria-label={t('lobby.recent')} className="mt-6 desktop:mt-0 desktop:border-l desktop:border-separator desktop:pl-6">
            <SectionTitle>{t('lobby.recent')}</SectionTitle>
            <div className="mt-2 -mx-4 flex gap-3 overflow-x-auto px-4 pb-1 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden desktop:mx-0 desktop:grid desktop:grid-cols-2 desktop:px-0">
              {recentGames.map((game) => (
                <div key={game.id} className="w-36 shrink-0 desktop:w-auto">
                  <GameCard game={game} />
                </div>
              ))}
            </div>
          </aside>
        ) : null}
      </div>
    </section>
  )
}
