import { Link } from 'react-router-dom'
import type { Game } from '../../lib/api/types'
import { t } from '../../lib/i18n'

/**
 * 游戏卡片：16:9 封面占位块（无外链图片，03 §5.1）。
 * 维护中卡片带蒙层且不可点击。
 */
export function GameCard({ game }: { game: Game }) {
  const maintenance = game.status === 'maintenance'

  const content = (
    <>
      <div className="relative aspect-video w-full overflow-hidden rounded-t-card bg-surface-2">
        <span
          aria-hidden="true"
          className="absolute inset-0 flex items-center justify-center text-[28px] font-bold text-ink-3/70"
        >
          {game.name.slice(0, 1)}
        </span>
        <div className="absolute top-2 left-2 flex gap-1">
          {game.isHot ? (
            <span className="rounded-pill bg-base/70 px-2 py-0.5 text-[11px] font-medium text-warning">
              {t('lobby.hot')}
            </span>
          ) : null}
          {game.isNew ? (
            <span className="rounded-pill bg-base/70 px-2 py-0.5 text-[11px] font-medium text-accent">
              {t('lobby.new')}
            </span>
          ) : null}
        </div>
        {maintenance ? (
          <div className="absolute inset-0 flex items-center justify-center bg-base/70 backdrop-blur-[2px]">
            <span className="rounded-pill bg-surface px-3 py-1 text-[13px] font-medium text-ink-2">
              {t('game.maintenance')}
            </span>
          </div>
        ) : null}
      </div>
      <div className="px-2.5 pt-2 pb-2.5">
        <p className="truncate text-[15px] leading-5 font-medium text-ink">{game.name}</p>
        <p className="truncate text-[12px] leading-4 text-ink-3">{game.provider}</p>
      </div>
    </>
  )

  if (maintenance) {
    return <div className="overflow-hidden rounded-card bg-surface">{content}</div>
  }

  return (
    <Link
      to={`/game/${game.id}`}
      className="block overflow-hidden rounded-card bg-surface transition-transform duration-150 active:scale-[0.98] motion-reduce:transition-none motion-reduce:active:scale-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
    >
      {content}
    </Link>
  )
}
