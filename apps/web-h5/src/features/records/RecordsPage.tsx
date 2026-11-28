import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Sheet } from '../../components/Sheet'
import { Skeleton } from '../../components/Skeleton'
import { Tabs } from '../../components/Tabs'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { BetRecord, BetStatus } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { serverNow } from '../../lib/time/serverTime'

// 投注记录（03 §5.6）：状态 Tab + 日期筛选 chips + 列表 + 详情 Sheet。
// 状态徽标与盈亏均为「符号 + 文字 + 颜色」三编码（03 §8、27 §2.2）。

type StatusTab = 'all' | 'pending' | 'settled' | 'void'
type DateRange = '7d' | '30d' | 'all'

const DAY_MS = 86_400_000

const RANGE_MS: Record<DateRange, number> = {
  '7d': 7 * DAY_MS,
  '30d': 30 * DAY_MS,
  all: Number.POSITIVE_INFINITY,
}

const STATUS_TABS: Array<{ value: StatusTab; labelKey: string }> = [
  { value: 'all', labelKey: 'records.tab.all' },
  { value: 'pending', labelKey: 'records.tab.pending' },
  { value: 'settled', labelKey: 'records.tab.settled' },
  { value: 'void', labelKey: 'records.tab.void' },
]

const RANGE_OPTIONS: Array<{ value: DateRange; labelKey: string }> = [
  { value: '7d', labelKey: 'records.range.7d' },
  { value: '30d', labelKey: 'records.range.30d' },
  { value: 'all', labelKey: 'records.range.all' },
]

const EMPTY_BETS: BetRecord[] = []

// 结算规则版本占位：接入真实接口后由注单数据返回（03 §5.6 详情字段）。
const SETTLEMENT_RULE_VERSION = 'v1.0'

const RESULT_BADGE_CLASS: Record<BetStatus, string> = {
  won: 'bg-success/15 text-success',
  lost: 'bg-danger/15 text-danger',
  pending: 'bg-surface-2 text-ink-2',
  void: 'bg-surface-2 text-ink-3',
}

const RESULT_LABEL_KEY: Record<BetStatus, string> = {
  won: 'records.result.won',
  lost: 'records.result.lost',
  pending: 'records.result.pending',
  void: 'records.result.void',
}

type AmountDisplay = { text: string; className: string }

function pad2(value: number): string {
  return String(value).padStart(2, '0')
}

/** 行内时间：MM-DD HH:mm。 */
function formatShortTime(ms: number): string {
  const date = new Date(ms)
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`
}

/** 详情时间：YYYY-MM-DD HH:mm:ss。 */
function formatFullTime(ms: number): string {
  const date = new Date(ms)
  const day = `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
  const time = `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())}`
  return `${day} ${time}`
}

function matchesStatus(status: BetStatus, tab: StatusTab): boolean {
  if (tab === 'all') return true
  if (tab === 'pending') return status === 'pending'
  if (tab === 'settled') return status === 'won' || status === 'lost'
  return status === 'void'
}

/** 派彩（含本金的总派彩，02 §5.6）：赢家带 + 号并着 success 色。 */
function payoutDisplay(record: BetRecord): AmountDisplay {
  if (record.status === 'pending') return { text: '—', className: 'text-ink-3' }
  const money = formatMoney(record.payoutMinor, record.currency)
  if (record.status === 'won') return { text: `+${money}`, className: 'text-success' }
  return { text: money, className: 'text-ink-2' }
}

/** 盈亏 = 总派彩 − 本金：符号 + 颜色双编码（文字由结果徽标承担）。 */
function profitDisplay(record: BetRecord): AmountDisplay {
  if (record.status === 'pending') return { text: '—', className: 'text-ink-3' }
  const netMinor = record.payoutMinor - record.stakeMinor
  if (netMinor > 0) {
    return { text: `+${formatMoney(netMinor, record.currency)}`, className: 'text-success' }
  }
  if (netMinor < 0) {
    return { text: `-${formatMoney(-netMinor, record.currency)}`, className: 'text-danger' }
  }
  return { text: formatMoney(0, record.currency), className: 'text-ink-2' }
}

/** 本地结果徽标：文字 + 颜色双编码，禁止仅靠颜色（03 §8）。 */
function ResultBadge({ status }: { status: BetStatus }) {
  return (
    <span
      className={`inline-flex h-6 items-center rounded-pill px-2 text-[12px] font-medium leading-none ${RESULT_BADGE_CLASS[status]}`}
    >
      {t(RESULT_LABEL_KEY[status])}
    </span>
  )
}

function DetailRow({
  label,
  value,
  valueClassName = 'text-ink',
}: {
  label: string
  value: ReactNode
  valueClassName?: string
}) {
  return (
    <div className="flex min-h-11 items-center justify-between gap-4 px-4 py-2">
      <dt className="shrink-0 text-[15px] text-ink-3">{label}</dt>
      <dd className={`min-w-0 break-words text-right text-[15px] ${valueClassName}`}>{value}</dd>
    </div>
  )
}

function BetDetail({ record }: { record: BetRecord }) {
  const payout = payoutDisplay(record)
  const profit = profitDisplay(record)

  return (
    <dl className="mt-1 [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
      <DetailRow label={t('records.field.status')} value={<ResultBadge status={record.status} />} />
      <DetailRow
        label={t('records.field.betId')}
        value={record.id}
        valueClassName="font-num text-ink"
      />
      <DetailRow
        label={t('records.field.time')}
        value={formatFullTime(record.createdAtMs)}
        valueClassName="font-num text-ink"
      />
      <DetailRow label={t('records.field.game')} value={record.gameName} />
      <DetailRow label={t('records.field.table')} value={record.tableName} />
      <DetailRow
        label={t('records.field.round')}
        value={record.roundId}
        valueClassName="font-num text-ink"
      />
      <DetailRow label={t('records.field.market')} value={t(`bet.${record.market}`)} />
      <DetailRow
        label={t('records.field.odds')}
        value={record.odds}
        valueClassName="font-num text-ink"
      />
      <DetailRow
        label={t('records.field.stake')}
        value={formatMoney(record.stakeMinor, record.currency)}
        valueClassName="font-num text-ink"
      />
      <DetailRow
        label={t('records.field.payout')}
        value={payout.text}
        valueClassName={`font-num ${payout.className}`}
      />
      <DetailRow
        label={t('records.field.profit')}
        value={profit.text}
        valueClassName={`font-num ${profit.className}`}
      />
      <DetailRow
        label={t('records.field.settlementRule')}
        value={SETTLEMENT_RULE_VERSION}
        valueClassName="font-num text-ink-2"
      />
    </dl>
  )
}

export default function RecordsPage() {
  const [tab, setTab] = useState<StatusTab>('all')
  const [range, setRange] = useState<DateRange>('all')
  const [selected, setSelected] = useState<BetRecord | null>(null)
  const navigate = useNavigate()
  const toast = useToast()

  const betsQuery = useQuery({
    queryKey: ['records', 'bets'],
    queryFn: () => api.records.listBets(),
  })

  const minCreatedAtMs = serverNow() - RANGE_MS[range]
  const visibleBets = (betsQuery.data ?? EMPTY_BETS)
    .filter((bet) => matchesStatus(bet.status, tab))
    .filter((bet) => bet.createdAtMs >= minCreatedAtMs)
    .sort((a, b) => b.createdAtMs - a.createdAtMs)

  const handleAppeal = () => {
    toast.show({ message: t('records.detail.appealToast'), type: 'success' })
  }

  return (
    <section>
      <Tabs
        options={STATUS_TABS.map(({ value, labelKey }) => ({ value, label: t(labelKey) }))}
        value={tab}
        onChange={(value) => setTab(value as StatusTab)}
      />

      <div role="group" aria-label={t('records.range.label')} className="mt-3 flex flex-wrap gap-2">
        {RANGE_OPTIONS.map(({ value, labelKey }) => {
          const active = range === value
          return (
            <button
              key={value}
              type="button"
              aria-pressed={active}
              onClick={() => setRange(value)}
              className={`inline-flex h-11 items-center rounded-pill border px-4 text-[15px] transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
                active
                  ? 'border-accent/40 bg-accent/10 font-medium text-accent'
                  : 'border-separator bg-surface text-ink-2'
              }`}
            >
              {t(labelKey)}
            </button>
          )
        })}
      </div>

      {betsQuery.isPending ? (
        <div className="mt-3 overflow-hidden rounded-card bg-surface" aria-busy="true">
          <div className="space-y-3 px-4 py-3">
            <span className="sr-only">{t('common.loading')}</span>
            {[0, 1, 2].map((key) => (
              <Skeleton key={key} variant="row" />
            ))}
          </div>
        </div>
      ) : betsQuery.isError ? (
        <Empty
          variant="error"
          title={t('records.error')}
          description={t('records.errorDesc')}
          actionLabel={t('common.retry')}
          onAction={() => void betsQuery.refetch()}
        />
      ) : (
        <>
          <p className="mt-3 text-[13px] text-ink-3" aria-live="polite">
            {t('records.count', { count: visibleBets.length })}
          </p>

          {visibleBets.length === 0 ? (
            <Empty
              title={t('records.empty')}
              description={t('records.emptyDesc')}
              actionLabel={t('records.emptyAction')}
              onAction={() => navigate('/')}
            />
          ) : (
            <div className="mt-2 overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
              {visibleBets.map((record) => {
                const payout = payoutDisplay(record)
                const profit = profitDisplay(record)
                return (
                  <button
                    key={record.id}
                    type="button"
                    data-testid="bet-row"
                    aria-haspopup="dialog"
                    onClick={() => setSelected(record)}
                    className="block w-full px-4 py-3 text-left transition-colors hover:bg-surface-2/60 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
                  >
                    <div className="flex items-start justify-between gap-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex items-baseline gap-2">
                          <span className="shrink-0 font-num text-[13px] text-ink-3">
                            {formatShortTime(record.createdAtMs)}
                          </span>
                          <span className="truncate text-[15px] font-medium text-ink">
                            {record.gameName}
                          </span>
                        </div>
                        <div className="mt-0.5 truncate text-[13px] text-ink-2">
                          {record.tableName} · {record.roundId}
                        </div>
                        <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1">
                          <span className="rounded-pill bg-surface-2 px-2 py-0.5 text-[12px] text-ink-2">
                            {t(`bet.${record.market}`)}
                          </span>
                          <span className="text-[11px] text-ink-3">
                            {t('records.field.odds')}
                          </span>
                          <span className="font-num text-[13px] text-ink">{record.odds}</span>
                          <span className="text-[11px] text-ink-3">
                            {t('records.field.stake')}
                          </span>
                          <span className="font-num text-[13px] text-ink">
                            {formatMoney(record.stakeMinor, record.currency)}
                          </span>
                        </div>
                      </div>
                      <div className="flex shrink-0 flex-col items-end gap-1">
                        <ResultBadge status={record.status} />
                        <span className="flex items-center gap-1.5">
                          <span className="text-[11px] leading-[15px] text-ink-3">
                            {t('records.field.payout')}
                          </span>
                          <span
                            className={`font-num text-[13px] font-semibold leading-[16px] ${payout.className}`}
                          >
                            {payout.text}
                          </span>
                        </span>
                        {record.status === 'pending' ? null : (
                          <span className="flex items-center gap-1.5">
                            <span className="text-[11px] leading-[15px] text-ink-3">
                              {t('records.field.profit')}
                            </span>
                            <span
                              className={`font-num text-[13px] font-semibold leading-[16px] ${profit.className}`}
                            >
                              {profit.text}
                            </span>
                          </span>
                        )}
                      </div>
                    </div>
                  </button>
                )
              })}
            </div>
          )}
        </>
      )}

      <Sheet
        open={selected !== null}
        onClose={() => setSelected(null)}
        title={t('records.detail.title')}
        footer={
          selected ? (
            <Button variant="secondary" className="w-full" onClick={handleAppeal}>
              {t('records.detail.appeal')}
            </Button>
          ) : undefined
        }
      >
        {selected ? <BetDetail record={selected} /> : null}
      </Sheet>
    </section>
  )
}
