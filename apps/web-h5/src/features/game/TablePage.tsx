import { formatMoneyMinor } from '@bcgame/fullend-contracts'
import { useQuery } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { useNavigate, useParams, useLocation } from 'react-router-dom'
import { Empty } from '../../components/Empty'
import { OddsButton } from '../../components/OddsButton'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import type { BetMarket, TableStatus } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { serverNow, syncServerTime } from '../../lib/time/serverTime'
import { useBetSlip } from '../betslip/store'
import { ChipSelector } from './ChipSelector'
import { RoadmapStrip } from './RoadmapStrip'
import { DEFAULT_CHIP_MINOR, TABLE_MARKETS } from './constants'

/** 距封盘 ≤10s 倒计时转为 warning。 */
const WARNING_THRESHOLD_MS = 10_000
/** 距封盘 ≤5s 禁止提交（03 §5.4）。 */
const SUBMIT_CUTOFF_MS = 5_000
const TICK_MS = 250
/** 定期刷新桌台，重新校准服务端时钟与封盘时间。 */
const SERVER_RESYNC_INTERVAL_MS = 30_000

function formatCountdown(remainingMs: number): string {
  const totalSeconds = Math.max(0, Math.ceil(remainingMs / 1000))
  const minutes = Math.floor(totalSeconds / 60)
  const seconds = totalSeconds % 60
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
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

/** 倒计时独立成叶子组件，避免 250ms 心跳驱动整页重渲染。 */
function TableCountdown({
  closesAtMs,
  serverTimeMs,
  status,
}: {
  closesAtMs: number
  serverTimeMs: number
  status: TableStatus
}) {
  const [clock, setClock] = useState({ serverTimeMs, nowMs: serverTimeMs })
  const nowMs = clock.serverTimeMs === serverTimeMs ? clock.nowMs : serverTimeMs

  useEffect(() => {
    if (status !== 'open') return
    const tickTimer = window.setInterval(() => {
      const now = serverNow()
      setClock({ serverTimeMs, nowMs: now })
      if (now >= closesAtMs) window.clearInterval(tickTimer)
    }, TICK_MS)
    return () => window.clearInterval(tickTimer)
  }, [closesAtMs, serverTimeMs, status])

  const remainingMs = Math.max(0, closesAtMs - nowMs)
  const closed = status !== 'open' || remainingMs <= 0
  const warning = !closed && remainingMs <= WARNING_THRESHOLD_MS

  return (
    <div
      role="timer"
      aria-label={t('countdown.label')}
      className={`font-num text-[34px] leading-[41px] font-bold tabular-nums ${
        warning ? 'text-warning-text' : 'text-ink'
      }`}
    >
      {formatCountdown(closed ? 0 : remainingMs)}
    </div>
  )
}

/**
 * 真人桌台（03 §5.3 / 27 §7.2，沉浸式：无 TopBar / TabBar）。
 * 倒计时以服务端时钟为唯一依据；封盘后投注项禁点，≤5s 锁定提交。
 */
export default function TablePage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const location = useLocation()

  const tableQuery = useQuery({
    queryKey: ['game', 'table', id],
    queryFn: () => api.game.getTable(id),
    enabled: id.length > 0,
    refetchInterval: SERVER_RESYNC_INTERVAL_MS,
  })
  const table = tableQuery.data ?? null

  const [clock, setClock] = useState<{ serverTimeMs: number; nowMs: number } | null>(null)
  const [stakeMinor, setStakeMinor] = useState(DEFAULT_CHIP_MINOR)

  const nowMs =
    clock && clock.serverTimeMs === table?.serverTimeMs
      ? clock.nowMs
      : (table?.serverTimeMs ?? 0)

  // 桌台加载/换局时校准服务端时钟；心跳仅在封盘/锁定阈值变化时写入状态，
  // 倒计时显示由 TableCountdown 自行刷新。
  useEffect(() => {
    if (!table) return
    syncServerTime(table.serverTimeMs)
    const tickTimer = window.setInterval(() => {
      const now = serverNow()
      const remaining = table.closesAtMs - now
      const nextClosed = table.status !== 'open' || remaining <= 0
      const nextLocked = nextClosed || remaining <= SUBMIT_CUTOFF_MS
      setClock((prev) => {
        const prevNow =
          prev && prev.serverTimeMs === table.serverTimeMs
            ? prev.nowMs
            : table.serverTimeMs
        const prevRemaining = table.closesAtMs - prevNow
        const prevClosed = table.status !== 'open' || prevRemaining <= 0
        const prevLocked = prevClosed || prevRemaining <= SUBMIT_CUTOFF_MS
        if (
          prev &&
          prev.serverTimeMs === table.serverTimeMs &&
          prevClosed === nextClosed &&
          prevLocked === nextLocked
        ) {
          return prev
        }
        return { serverTimeMs: table.serverTimeMs, nowMs: now }
      })
      if (now >= table.closesAtMs) window.clearInterval(tickTimer)
    }, TICK_MS)
    return () => window.clearInterval(tickTimer)
  }, [table])

  const clearSelections = useBetSlip((state) => state.clear)
  useEffect(() => {
    // 选择只属于当前桌台局号；离开或换局立即失效，避免其他页面提交旧局注单。
    clearSelections()
    return clearSelections
  }, [clearSelections, id, table?.roundId])

  const remainingMs = table ? Math.max(0, table.closesAtMs - nowMs) : 0
  const closed = table ? table.status !== 'open' || remainingMs <= 0 : true
  const submittingLocked = closed || remainingMs <= SUBMIT_CUTOFF_MS

  const setLocked = useBetSlip((state) => state.setLocked)
  useEffect(() => {
    setLocked(submittingLocked)
    return () => setLocked(false)
  }, [setLocked, submittingLocked])

  const selections = useBetSlip((state) => state.selections)

  const goBack = () => {
    if (location.key === 'default') {
      navigate('/', { replace: true })
    } else {
      navigate(-1)
    }
  }

  const handleSelect = (market: BetMarket) => {
    if (!table || closed) return
    const selectionId = `${table.id}:${market}`
    const exists = useBetSlip
      .getState()
      .selections.some((item) => item.id === selectionId)
    // 已选项保持原注额（筹码只影响新选择，03 §5.3）。
    if (exists) return
    useBetSlip.getState().add({
      id: selectionId,
      market,
      odds: table.odds[market],
      stakeMinor,
      tableId: table.id,
      tableName: table.name,
      gameId: table.gameId,
      roundId: table.roundId,
      currency: table.currency,
      limitMaxMinor: table.limitMaxMinor,
    })
  }

  const isSelected = (market: BetMarket) =>
    selections.some((item) => item.id === `${id}:${market}`)

  return (
    <div className="mx-auto min-h-dvh max-w-md pb-44 tablet:max-w-5xl desktop:max-w-7xl desktop:pb-28">
      <h1 className="sr-only">{t('page.table')}</h1>

      <header className="sticky top-0 z-20 border-b-[0.5px] border-separator bg-base/90 pt-[env(safe-area-inset-top)] backdrop-blur-xl">
        <div className="mx-auto flex h-14 w-full max-w-7xl items-center gap-1 pr-3 desktop:h-16">
          <button
            type="button"
            onClick={goBack}
            aria-label={t('common.back')}
            className="flex h-11 w-11 shrink-0 items-center justify-center text-accent-text active:opacity-60 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
          >
            <BackIcon />
          </button>
          <div className="min-w-0 flex-1">
            <div className="truncate text-[17px] leading-[22px] font-semibold text-ink">
              {table ? table.name : t('page.table')}
            </div>
            {table ? (
              <div className="truncate font-num text-[12px] leading-4 text-ink-3 tabular-nums">
                #{table.roundId} · {t('table.limitLabel')}{' '}
                {formatMoneyMinor(table.limitMinMinor, table.currency)}–
                {formatMoneyMinor(table.limitMaxMinor, table.currency)}
              </div>
            ) : null}
          </div>
          {table ? (
            <span
              className={`flex shrink-0 items-center gap-1.5 rounded-pill px-2.5 py-1 text-[12px] font-medium ${
                closed ? 'bg-warning/10 text-warning-text' : 'bg-success/10 text-success-text'
              }`}
            >
              <span
                aria-hidden="true"
                className={`h-1.5 w-1.5 rounded-pill ${closed ? 'bg-warning' : 'bg-success'}`}
              />
              {closed ? t('table.locked') : t('table.statusOpen')}
            </span>
          ) : null}
        </div>
      </header>

      {tableQuery.isPending ? (
        <div className="space-y-3 px-4 pt-4">
          <Skeleton variant="card" />
          <Skeleton lines={2} />
          <div className="grid grid-cols-2 gap-2">
            {TABLE_MARKETS.map((market) => (
              <div key={market} aria-hidden="true" className="h-11 rounded-control bg-surface-2" />
            ))}
          </div>
        </div>
      ) : !table ? (
        <Empty
          variant="error"
          title={t('game.error.tableNotFound')}
          actionLabel={t('game.backToLobby')}
          onAction={() => navigate('/', { replace: true })}
        />
      ) : (
        <>
          <div className="mx-auto mt-3 grid w-full max-w-7xl gap-4 px-4 tablet:grid-cols-[minmax(0,1.35fr)_minmax(18rem,1fr)] tablet:gap-6 tablet:px-6 desktop:gap-8 desktop:px-8">
            <div className="min-w-0">
              <div
                role="img"
                aria-label={t('table.video')}
                className="relative aspect-video w-full overflow-hidden rounded-card bg-surface-2"
              >
                <div className="absolute inset-0 flex items-center justify-center text-[13px] text-ink-3">
                  {t('table.video')}
                </div>
                <span className="absolute top-2 left-2 rounded-pill bg-base/70 px-2 py-0.5 font-num text-[12px] text-ink tabular-nums">
                  #{table.roundId}
                </span>
                <span className="absolute top-2 right-2 flex items-center gap-1.5 rounded-pill bg-base/70 px-2 py-0.5 text-[12px] text-ink-2">
                  <span aria-hidden="true" className="h-1.5 w-1.5 rounded-pill bg-success" />
                  {t('table.networkGood')}
                </span>
              </div>

              <div className="mt-3 flex items-end justify-between">
                <div>
                  <div className="text-[13px] leading-[18px] text-ink-3">
                    {t('countdown.label')}
                  </div>
                  <TableCountdown
                    closesAtMs={table.closesAtMs}
                    serverTimeMs={table.serverTimeMs}
                    status={table.status}
                  />
                </div>
                <div className="pb-1 text-right">
                  <div className="text-[13px] leading-[18px] text-ink-3">
                    {t('table.limitLabel')}
                  </div>
                  <div className="font-num text-[15px] leading-5 text-ink tabular-nums">
                    {formatMoneyMinor(table.limitMinMinor, table.currency)}–
                    {formatMoneyMinor(table.limitMaxMinor, table.currency)}
                  </div>
                </div>
              </div>

              <div className="mt-4">
                <RoadmapStrip roadmap={table.roadmap} />
              </div>
            </div>

            <div className="min-w-0 rounded-card bg-surface p-3 tablet:p-4">
              <div className="grid grid-cols-2 gap-2">
                {TABLE_MARKETS.map((market) => (
                  <div key={market} className={market === 'tie' ? 'col-span-2' : ''}>
                    <OddsButton
                      market={market}
                      odds={table.odds[market]}
                      selected={isSelected(market)}
                      disabled={closed}
                      onSelect={handleSelect}
                    />
                  </div>
                ))}
              </div>
              {closed ? (
                <p className="mt-2 text-center text-[13px] leading-[18px] text-warning-text">
                  {t('table.locked')}
                </p>
              ) : null}

              <div className="mt-4 border-t border-separator pt-4">
                <ChipSelector
                  valueMinor={stakeMinor}
                  currency={table.currency}
                  limitMinMinor={table.limitMinMinor}
                  limitMaxMinor={table.limitMaxMinor}
                  onChange={setStakeMinor}
                />
              </div>
            </div>
          </div>
        </>
      )}
    </div>
  )
}
