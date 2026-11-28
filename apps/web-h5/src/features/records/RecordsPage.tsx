import { useInfiniteQuery } from '@tanstack/react-query'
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
import type {
  BetsFilter,
  BetRecord,
  BetStatus,
  DepositOrder,
  OrderStatus,
  Page,
  WithdrawalOrder,
} from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { formatDateTime, formatShortDateTime } from '../../lib/time/format'
import { serverNow } from '../../lib/time/serverTime'

// 记录页（03 §5.6 + W10）：充值 / 提现 / 注单三个顶层 Tab，全部走 cursor 分页。
// 充值/提现使用订单接口；注单保留状态 Tab + 日期筛选 + 详情 Sheet。

type RecordsTab = 'deposit' | 'withdraw' | 'bet'
type OrderRecord = DepositOrder | WithdrawalOrder
type DateRange = '7d' | '30d' | 'all'

const PAGE_SIZE = 5
const DAY_MS = 86_400_000

const RANGE_MS: Record<DateRange, number> = {
  '7d': 7 * DAY_MS,
  '30d': 30 * DAY_MS,
  all: Number.POSITIVE_INFINITY,
}

const TOP_TABS: Array<{ value: RecordsTab; labelKey: string }> = [
  { value: 'deposit', labelKey: 'records.kind.deposit' },
  { value: 'withdraw', labelKey: 'records.kind.withdraw' },
  { value: 'bet', labelKey: 'records.kind.bet' },
]

const STATUS_TABS: Array<{ value: BetsFilter; labelKey: string }> = [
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

const ORDER_STATUS_CLASS: Record<OrderStatus, string> = {
  pending: 'bg-warning/15 text-warning',
  paid: 'bg-success/15 text-success',
  reviewing: 'bg-warning/15 text-warning',
  approved: 'bg-accent/10 text-accent',
  paying: 'bg-warning/15 text-warning',
  success: 'bg-success/15 text-success',
  failed: 'bg-danger/15 text-danger',
  refunded: 'bg-surface-2 text-ink-2',
  rejected: 'bg-danger/15 text-danger',
  cancelled: 'bg-surface-2 text-ink-3',
}

const ORDER_STATUS_LABEL_KEY: Record<OrderStatus, string> = {
  pending: 'records.order.status.pending',
  paid: 'records.order.status.paid',
  reviewing: 'records.order.status.reviewing',
  approved: 'records.order.status.approved',
  paying: 'records.order.status.paying',
  success: 'records.order.status.success',
  failed: 'records.order.status.failed',
  refunded: 'records.order.status.refunded',
  rejected: 'records.order.status.rejected',
  cancelled: 'records.order.status.cancelled',
}

type AmountDisplay = { text: string; className: string }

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

function OrderStatusBadge({ status }: { status: OrderStatus }) {
  return (
    <span
      className={`inline-flex h-5 items-center rounded-pill px-1.5 text-[11px] font-medium leading-none ${ORDER_STATUS_CLASS[status]}`}
    >
      {t(ORDER_STATUS_LABEL_KEY[status])}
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
        value={formatDateTime(record.createdAtMs, { seconds: true })}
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

function ListSkeleton() {
  return (
    <div className="mt-3 overflow-hidden rounded-card bg-surface" aria-busy="true">
      <div className="space-y-3 px-4 py-3">
        <span className="sr-only">{t('common.loading')}</span>
        {[0, 1, 2].map((key) => (
          <Skeleton key={key} variant="row" />
        ))}
      </div>
    </div>
  )
}

function LoadedCount({ count }: { count: number }) {
  return (
    <p className="mt-3 text-[13px] text-ink-3" aria-live="polite">
      {t('records.loaded', { count })}
    </p>
  )
}

function LoadMore({
  hasNextPage,
  loading,
  onLoadMore,
}: {
  hasNextPage: boolean
  loading: boolean
  onLoadMore: () => void
}) {
  if (!hasNextPage) {
    return <p className="mt-3 pb-2 text-center text-[13px] text-ink-3">{t('records.noMore')}</p>
  }
  return (
    <Button
      variant="secondary"
      className="mt-3 w-full"
      disabled={loading}
      onClick={onLoadMore}
    >
      {loading ? t('records.loadMore.loading') : t('records.loadMore')}
    </Button>
  )
}

function OrderRow({ type, order }: { type: 'deposit' | 'withdraw'; order: OrderRecord }) {
  const amountMinor = type === 'deposit' ? order.amountMinor : -order.amountMinor
  return (
    <div data-testid="order-row" className="flex items-start justify-between gap-3 px-4 py-3">
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="shrink-0 font-num text-[13px] text-ink-3">
            {formatDateTime(order.createdAtMs)}
          </span>
          <span className="truncate font-num text-[15px] font-medium text-ink">{order.id}</span>
          <OrderStatusBadge status={order.status} />
        </div>
        <div className="mt-0.5 text-[13px] text-ink-2">
          {t(type === 'deposit' ? 'records.kind.deposit' : 'records.kind.withdraw')}
        </div>
      </div>
      <span
        className={`shrink-0 font-num text-[17px] font-medium leading-[22px] ${
          amountMinor >= 0 ? 'text-success' : 'text-danger'
        }`}
      >
        {amountMinor >= 0 ? '+' : ''}
        {formatMoney(amountMinor, order.currency)}
      </span>
    </div>
  )
}

function OrdersPanel({ type }: { type: 'deposit' | 'withdraw' }) {
  const navigate = useNavigate()
  const query = useInfiniteQuery({
    queryKey: ['records', 'orders', type],
    queryFn: async ({ pageParam }): Promise<Page<OrderRecord>> =>
      type === 'deposit'
        ? api.wallet.listDepositOrders({ cursor: pageParam, limit: PAGE_SIZE })
        : api.wallet.listWithdrawalOrders({ cursor: pageParam, limit: PAGE_SIZE }),
    initialPageParam: null as string | null,
    getNextPageParam: (last) => (last.hasMore ? last.nextCursor : null),
  })

  const items = query.data?.pages.flatMap((page) => page.items) ?? []

  if (query.isPending) return <ListSkeleton />
  if (query.isError) {
    return (
      <Empty
        variant="error"
        title={t('records.order.error')}
        description={t('records.order.errorDesc')}
        actionLabel={t('common.retry')}
        onAction={() => void query.refetch()}
      />
    )
  }
  if (items.length === 0) {
    return (
      <Empty
        title={t('records.order.empty')}
        description={t('records.order.emptyDesc')}
        actionLabel={
          type === 'deposit' ? t('records.tx.goDeposit') : t('records.tx.goWithdraw')
        }
        onAction={() => navigate(type === 'deposit' ? '/wallet/deposit' : '/wallet/withdraw')}
      />
    )
  }

  return (
    <>
      <LoadedCount count={items.length} />
      <div className="mt-2 overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
        {items.map((order) => (
          <OrderRow key={order.id} type={type} order={order} />
        ))}
      </div>
      <LoadMore
        hasNextPage={query.hasNextPage}
        loading={query.isFetchingNextPage}
        onLoadMore={() => void query.fetchNextPage()}
      />
    </>
  )
}

function BetsPanel() {
  const [status, setStatus] = useState<BetsFilter>('all')
  const [range, setRange] = useState<DateRange>('all')
  const [selected, setSelected] = useState<BetRecord | null>(null)
  const navigate = useNavigate()
  const toast = useToast()

  const query = useInfiniteQuery({
    queryKey: ['records', 'bets', status, range],
    queryFn: ({ pageParam }) =>
      api.records.listBets({
        status,
        fromMs: range === 'all' ? undefined : serverNow() - RANGE_MS[range],
        cursor: pageParam,
        limit: PAGE_SIZE,
      }),
    initialPageParam: null as string | null,
    getNextPageParam: (last) => (last.hasMore ? last.nextCursor : null),
  })

  const items = query.data?.pages.flatMap((page) => page.items) ?? []

  const handleAppeal = () => {
    toast.show({ message: t('records.detail.appealToast'), type: 'success' })
  }

  return (
    <>
      <Tabs
        variant="pill"
        options={STATUS_TABS.map(({ value, labelKey }) => ({ value, label: t(labelKey) }))}
        value={status}
        onChange={(value) => setStatus(value as BetsFilter)}
      />

      <div role="group" aria-label={t('records.range.label')} className="mt-2 flex flex-wrap gap-2">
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

      {query.isPending ? (
        <ListSkeleton />
      ) : query.isError ? (
        <Empty
          variant="error"
          title={t('records.error')}
          description={t('records.errorDesc')}
          actionLabel={t('common.retry')}
          onAction={() => void query.refetch()}
        />
      ) : items.length === 0 ? (
        <Empty
          title={t('records.empty')}
          description={t('records.emptyDesc')}
          actionLabel={t('records.emptyAction')}
          onAction={() => navigate('/')}
        />
      ) : (
        <>
          <LoadedCount count={items.length} />

          <div className="mt-2 overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
            {items.map((record) => {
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
                          {formatShortDateTime(record.createdAtMs)}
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
                        <span className="text-[11px] text-ink-3">{t('records.field.odds')}</span>
                        <span className="font-num text-[13px] text-ink">{record.odds}</span>
                        <span className="text-[11px] text-ink-3">{t('records.field.stake')}</span>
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

          <LoadMore
            hasNextPage={query.hasNextPage}
            loading={query.isFetchingNextPage}
            onLoadMore={() => void query.fetchNextPage()}
          />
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
    </>
  )
}

export default function RecordsPage() {
  const [tab, setTab] = useState<RecordsTab>('deposit')

  return (
    <section>
      <Tabs
        options={TOP_TABS.map(({ value, labelKey }) => ({ value, label: t(labelKey) }))}
        value={tab}
        onChange={(value) => setTab(value as RecordsTab)}
      />

      {tab === 'bet' ? <BetsPanel /> : <OrdersPanel type={tab} />}
    </section>
  )
}
