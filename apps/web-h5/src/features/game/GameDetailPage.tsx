import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams } from 'react-router-dom'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { BACCARAT_TABLE_ID, TABLE_MARKETS } from './constants'

function InfoRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex min-h-11 items-center justify-between gap-3 px-4 py-2.5">
      <span className="text-[15px] text-ink-2">{label}</span>
      <span className="truncate text-[15px] font-medium text-ink">{value}</span>
    </div>
  )
}

function ChevronIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="h-4 w-4 text-ink-3 transition-transform duration-200 group-open:rotate-180 motion-reduce:transition-none"
    >
      <path d="m6 9 6 6 6-6" />
    </svg>
  )
}

/** 游戏详情（03 §5.2 / 27 §7.1）：封面、信息、玩法说明、赔率表、合规提示、立即游戏。 */
export default function GameDetailPage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()

  const gameQuery = useQuery({
    queryKey: ['game', 'detail', id],
    queryFn: () => api.game.getGame(id),
    enabled: id.length > 0,
  })
  const categoriesQuery = useQuery({
    queryKey: ['lobby', 'categories'],
    queryFn: api.lobby.listCategories,
  })
  const tableQuery = useQuery({
    queryKey: ['game', 'table', BACCARAT_TABLE_ID],
    queryFn: () => api.game.getTable(BACCARAT_TABLE_ID),
  })

  const game = gameQuery.data
  const maintenance = game?.status === 'maintenance'
  const categoryName =
    categoriesQuery.data?.find((category) => category.id === game?.categoryId)?.name ?? '—'

  if (gameQuery.isPending) {
    return (
      <div className="space-y-3">
        <Skeleton variant="card" />
        <Skeleton lines={2} />
        <Skeleton lines={3} />
        <div aria-hidden="true" className="h-12 rounded-control bg-surface-2" />
      </div>
    )
  }

  if (!game) {
    return (
      <Empty
        variant="error"
        title={t('game.notFound')}
        actionLabel={t('game.backToLobby')}
        onAction={() => navigate('/', { replace: true })}
      />
    )
  }

  return (
    <article className="space-y-4">
      <div className="relative aspect-video w-full overflow-hidden rounded-card bg-surface-2">
        <span
          aria-hidden="true"
          className="absolute inset-0 flex items-center justify-center text-[44px] font-bold text-ink-3/70"
        >
          {game.name.slice(0, 1)}
        </span>
        {game.isHot ? (
          <span className="absolute top-2 left-2 rounded-pill bg-base/70 px-2 py-0.5 text-[11px] font-medium text-ink-2">
            {t('lobby.hot')}
          </span>
        ) : null}
      </div>

      <header>
        <h1 className="text-[28px] leading-[34px] font-bold text-ink">{game.name}</h1>
        <p className="mt-1 text-[15px] text-ink-2">
          {t('game.provider')} · {game.provider}
        </p>
      </header>

      <div className="overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
        <InfoRow label={t('game.category')} value={categoryName} />
        <InfoRow
          label={t('game.status')}
          value={maintenance ? t('game.maintenance') : t('game.statusOnline')}
        />
      </div>

      <details className="group overflow-hidden rounded-card bg-surface">
        <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-4 py-2.5 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent [&::-webkit-details-marker]:hidden">
          <span className="text-[17px] font-medium text-ink">{t('game.about')}</span>
          <ChevronIcon />
        </summary>
        <p className="border-t-[0.5px] border-separator px-4 py-3 text-[15px] leading-[21px] text-ink-2">
          {t('game.howToPlay')}
        </p>
      </details>

      <section aria-label={t('game.oddsTitle')} className="rounded-card bg-surface">
        <h2 className="px-4 pt-3 text-[17px] font-semibold text-ink">{t('game.oddsTitle')}</h2>
        <table className="mt-1 w-full">
          <caption className="sr-only">{t('game.oddsTitle')}</caption>
          <thead>
            <tr className="text-left text-[13px] text-ink-3">
              <th scope="col" className="px-4 py-2 font-normal">
                {t('bet.market')}
              </th>
              <th scope="col" className="px-4 py-2 text-right font-normal">
                {t('bet.odds')}
              </th>
            </tr>
          </thead>
          <tbody className="[&>tr+tr]:border-t-[0.5px] [&>tr+tr]:border-separator">
            {TABLE_MARKETS.map((market) => (
              <tr key={market}>
                <td className="px-4 py-2.5 text-[15px] text-ink">{t(`bet.${market}`)}</td>
                <td className="px-4 py-2.5 text-right font-num text-[15px] text-ink tabular-nums">
                  {tableQuery.data?.odds[market] ?? '—'}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        <p className="border-t-[0.5px] border-separator px-4 py-3 text-[12px] leading-4 text-ink-3">
          {t('game.oddsHint')}
        </p>
      </section>

      <section aria-label={t('game.compliance')} className="rounded-card bg-surface px-4 py-3">
        <h2 className="text-[17px] font-semibold text-ink">{t('game.compliance')}</h2>
        <ul className="mt-2 space-y-1.5 text-[13px] leading-[18px] text-ink-2">
          <li className="flex gap-2">
            <span aria-hidden="true" className="mt-[7px] h-1 w-1 shrink-0 rounded-pill bg-ink-3" />
            {t('game.complianceAge')}
          </li>
          <li className="flex gap-2">
            <span aria-hidden="true" className="mt-[7px] h-1 w-1 shrink-0 rounded-pill bg-ink-3" />
            {t('game.complianceResponsible')}
          </li>
          <li className="flex gap-2">
            <span aria-hidden="true" className="mt-[7px] h-1 w-1 shrink-0 rounded-pill bg-ink-3" />
            {t('game.complianceRegion')}
          </li>
        </ul>
      </section>

      <div>
        <button
          type="button"
          disabled={maintenance}
          onClick={() => navigate(`/table/${BACCARAT_TABLE_ID}`)}
          className="h-12 w-full rounded-control bg-accent text-[17px] font-semibold text-white transition-opacity active:opacity-80 disabled:cursor-not-allowed disabled:opacity-40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          {t('game.playNow')}
        </button>
        {maintenance ? (
          <p className="mt-2 text-center text-[13px] leading-[18px] text-ink-3">
            {t('game.maintenanceHint')}
          </p>
        ) : null}
      </div>
    </article>
  )
}
