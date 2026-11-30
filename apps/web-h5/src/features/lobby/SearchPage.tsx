import { useQuery } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { GameCard } from './GameCard'

const SEARCH_SKELETON_KEYS = ['sk-1', 'sk-2', 'sk-3', 'sk-4']
const SEARCH_DEBOUNCE_MS = 250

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

/** 游戏搜索（03 §5.1）：输入 + 结果网格 + 搜索空态。 */
export default function SearchPage() {
  const navigate = useNavigate()
  const location = useLocation()
  const [keyword, setKeyword] = useState('')
  const [debouncedKeyword, setDebouncedKeyword] = useState('')
  const trimmed = debouncedKeyword

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedKeyword(keyword.trim()), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [keyword])

  const searchQuery = useQuery({
    queryKey: ['lobby', 'search', trimmed],
    queryFn: ({ signal }) => api.lobby.searchGames(trimmed, signal),
    enabled: trimmed.length > 0,
  })

  const goBack = () => {
    if (location.key === 'default') {
      navigate('/', { replace: true })
    } else {
      navigate(-1)
    }
  }

  const results = searchQuery.data ?? []

  return (
    <section>
      <h1 className="sr-only">{t('page.search')}</h1>

      <div className="flex items-center gap-1">
        <div className="relative flex-1">
          <span className="absolute top-1/2 left-3 -translate-y-1/2 text-ink-3">
            <SearchIcon />
          </span>
          <input
            type="search"
            value={keyword}
            onChange={(event) => {
              const value = event.target.value
              setKeyword(value)
              if (!value.trim()) setDebouncedKeyword('')
            }}
            placeholder={t('lobby.search')}
            aria-label={t('lobby.search')}
            className="h-11 w-full rounded-pill bg-surface-2 pr-4 pl-10 text-[17px] text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          />
        </div>
        <button
          type="button"
          onClick={goBack}
          className="h-11 px-2 text-[15px] text-accent-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          {t('common.cancel')}
        </button>
      </div>

      {keyword.trim().length === 0 ? (
        <p className="mt-8 text-center text-[15px] leading-[21px] text-ink-3">
          {t('lobby.searchTip')}
        </p>
      ) : keyword.trim() !== trimmed || searchQuery.isPending ? (
        <div className="mt-4 grid grid-cols-2 gap-3">
          {SEARCH_SKELETON_KEYS.map((key) => (
            <div key={key} className="overflow-hidden rounded-card bg-surface">
              <Skeleton variant="card" />
              <div className="px-2.5 pt-2 pb-2.5">
                <Skeleton lines={2} />
              </div>
            </div>
          ))}
        </div>
      ) : searchQuery.isError ? (
        <Empty
          variant="error"
          title={t('lobby.loadError')}
          actionLabel={t('common.retry')}
          onAction={() => void searchQuery.refetch()}
        />
      ) : results.length === 0 ? (
        <Empty
          variant="search"
          title={t('lobby.searchEmpty')}
          description={t('lobby.searchEmptyHint')}
        />
      ) : (
        <div className="mt-4 grid grid-cols-2 gap-3">
          {results.map((game) => (
            <GameCard key={game.id} game={game} />
          ))}
        </div>
      )}
    </section>
  )
}
