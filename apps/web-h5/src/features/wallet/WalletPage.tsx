import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Progress } from '../../components/Progress'
import { Segmented } from '../../components/Segmented'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { TxItem, TxType } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { serverNow } from '../../lib/time/serverTime'
import { dayGroupOf, formatClock, type DayGroup } from './walletFormat'

const GROUP_ORDER: DayGroup[] = ['today', 'yesterday', 'earlier']

const CURRENCY_OPTIONS = [
  { value: 'CNY', label: 'CNY' },
  { value: 'USDT', label: 'USDT' },
]

function TxIcon({ type }: { type: TxType }) {
  const iconProps = {
    'aria-hidden': true,
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 1.8,
    strokeLinecap: 'round',
    strokeLinejoin: 'round',
    className: 'h-[18px] w-[18px]',
  } as const

  switch (type) {
    case 'deposit':
      return (
        <svg {...iconProps}>
          <path d="M12 4v10" />
          <path d="m8 10 4 4 4-4" />
          <path d="M5 20h14" />
        </svg>
      )
    case 'withdraw':
      return (
        <svg {...iconProps}>
          <path d="M12 14V4" />
          <path d="m8 8 4-4 4 4" />
          <path d="M5 20h14" />
        </svg>
      )
    case 'win':
      return (
        <svg {...iconProps}>
          <path d="M8 4h8v5a4 4 0 0 1-8 0z" />
          <path d="M8 6H5v1a3 3 0 0 0 3 3M16 6h3v1a3 3 0 0 1-3 3" />
          <path d="M12 13v4" />
          <path d="M8 20h8" />
        </svg>
      )
    case 'bonus':
      return (
        <svg {...iconProps}>
          <rect x="4" y="9" width="16" height="11" rx="1.5" />
          <path d="M3 6h18v3H3zM12 6v14" />
          <path d="M12 6c-1.5-3-5.5-3-5.5-.5S9.5 6 12 6zM12 6c1.5-3 5.5-3 5.5-.5S14.5 6 12 6z" />
        </svg>
      )
    case 'commission':
      return (
        <svg {...iconProps}>
          <circle cx="9" cy="9" r="3" />
          <path d="M3.5 19c0-3 2.5-5 5.5-5s5.5 2 5.5 5" />
          <path d="M16 5.5a3 3 0 0 1 0 7" />
          <path d="M17.5 14.5c2 .6 3.5 2.2 3.5 4.5" />
        </svg>
      )
    default:
      return (
        <svg {...iconProps}>
          <rect x="4" y="4" width="16" height="16" rx="3" />
          <path d="M8 8h8v8H8z" />
        </svg>
      )
  }
}

function TxRow({ tx }: { tx: TxItem }) {
  const positive = tx.amountMinor >= 0
  return (
    <div className="flex min-h-11 items-center gap-3 px-4 py-2.5">
      <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-pill bg-surface-2 text-ink-2">
        <TxIcon type={tx.type} />
      </span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-2">
          <span className="truncate text-[17px] leading-[22px] text-ink">
            {t(`wallet.txType.${tx.type}`)}
          </span>
          {tx.status === 'pending' ? (
            <span className="shrink-0 rounded-pill bg-warning/15 px-1.5 py-0.5 text-[11px] font-medium leading-[13px] text-warning-text">
              {t('wallet.tx.pending')}
            </span>
          ) : null}
        </span>
        <span className="truncate text-[13px] leading-[18px] text-ink-3">
          {formatClock(tx.createdAtMs)}
        </span>
      </span>
      <span className="flex shrink-0 flex-col items-end">
        <span
          className={`font-num text-[17px] font-medium leading-[22px] ${
            positive ? 'text-success-text' : 'text-danger-text'
          }`}
        >
          {positive ? '+' : ''}
          {formatMoney(tx.amountMinor, tx.currency)}
        </span>
        <span className="font-num text-[11px] leading-[13px] text-ink-3">
          {t('wallet.tx.balanceAfter', {
            amount: formatMoney(tx.balanceAfterMinor, tx.currency),
          })}
        </span>
      </span>
    </div>
  )
}

function TransactionSkeleton() {
  return (
    <div aria-busy="true" className="rounded-card bg-surface px-4 py-4">
      <span className="sr-only">{t('common.loading')}</span>
      <div className="flex flex-col gap-4">
        {Array.from({ length: 5 }, (_, index) => (
          <Skeleton key={index} variant="row" />
        ))}
      </div>
    </div>
  )
}

export default function WalletPage() {
  const navigate = useNavigate()
  const toast = useToast()

  const summaryQuery = useQuery({
    queryKey: ['wallet', 'summary'],
    queryFn: api.wallet.getSummary,
  })
  const transactionsQuery = useQuery({
    queryKey: ['wallet', 'transactions'],
    queryFn: () => api.wallet.listTransactions({ limit: 12 }),
  })

  const summary = summaryQuery.data
  const transactions = transactionsQuery.data?.items

  const grouped = useMemo(() => {
    if (!transactions) return []
    const now = serverNow()
    const buckets: Record<DayGroup, TxItem[]> = { today: [], yesterday: [], earlier: [] }
    for (const tx of [...transactions].sort((a, b) => b.createdAtMs - a.createdAtMs)) {
      buckets[dayGroupOf(tx.createdAtMs, now)].push(tx)
    }
    return GROUP_ORDER.filter((group) => buckets[group].length > 0).map((group) => ({
      group,
      items: buckets[group],
    }))
  }, [transactions])

  const totalMinor = summary
    ? summary.availableMinor + summary.lockedMinor + summary.pendingMinor + summary.bonusMinor
    : null
  const wagerRequiredMinor = summary?.wagerRequiredMinor ?? 0
  const wagerDoneMinor = summary?.wagerDoneMinor ?? 0
  const wagerRemaining = Math.max(0, wagerRequiredMinor - wagerDoneMinor)
  const wagerProgressPercent = wagerRequiredMinor > 0
    ? Math.min(100, Math.max(0, Math.round(wagerDoneMinor / wagerRequiredMinor * 100)))
    : 0

  const toastTransferUnavailable = () => {
    toast.show({ message: t('wallet.transferUnavailable'), type: 'info' })
  }

  return (
    <section>
      <h1 className="text-[34px] font-bold leading-[41px] text-ink">{t('page.wallet')}</h1>

      <div className="mt-4 rounded-card bg-surface p-4">
        {summaryQuery.isError ? (
          <div aria-live="assertive">
            <Empty
              variant="error"
              title={t('wallet.error.loadFailed')}
              actionLabel={t('common.retry')}
              onAction={() => void summaryQuery.refetch()}
            />
          </div>
        ) : (
          <>
        <p className="text-[13px] leading-[18px] text-ink-2">{t('wallet.total')}</p>
        {totalMinor === null ? (
          <div
            aria-hidden="true"
            className="mt-1 h-[41px] w-48 animate-pulse rounded-control bg-ink-3/20"
          />
        ) : (
          <p
            role="status"
            aria-live="polite"
            className="mt-1 truncate font-num text-[34px] font-bold leading-[41px] text-ink"
          >
            {formatMoney(totalMinor, summary?.currency ?? 'CNY')}
          </p>
        )}

        <div className="mt-3 grid grid-cols-4 gap-2 border-t-[0.5px] border-separator pt-3">
          <div className="min-w-0">
            <span className="block text-[13px] leading-[18px] text-ink-3">
              {t('wallet.available')}
            </span>
            <span className="block truncate font-num text-[15px] leading-[20px] text-ink">
              {summary ? formatMoney(summary.availableMinor, summary.currency) : '—'}
            </span>
          </div>
          <div className="min-w-0">
            <span className="block text-[13px] leading-[18px] text-ink-3">
              {t('wallet.locked')}
            </span>
            <span className="block truncate font-num text-[15px] leading-[20px] text-ink">
              {summary ? formatMoney(summary.lockedMinor, summary.currency) : '—'}
            </span>
          </div>
          <div className="min-w-0">
            <span className="block text-[13px] leading-[18px] text-ink-3">
              {t('wallet.pending')}
            </span>
            <span className="block truncate font-num text-[15px] leading-[20px] text-ink">
              {summary ? formatMoney(summary.pendingMinor, summary.currency) : '—'}
            </span>
          </div>
          <div className="min-w-0">
            <span className="block text-[13px] leading-[18px] text-ink-3">
              {t('wallet.bonus')}
            </span>
            <span className="block truncate font-num text-[15px] leading-[20px] text-ink">
              {summary ? formatMoney(summary.bonusMinor, summary.currency) : '—'}
            </span>
          </div>
        </div>

        <div className="mt-4 grid grid-cols-3 gap-2">
          <Button onClick={() => navigate('/wallet/deposit')}>{t('wallet.deposit')}</Button>
          <Button variant="secondary" onClick={() => navigate('/wallet/withdraw')}>
            {t('wallet.withdraw')}
          </Button>
          <Button variant="secondary" onClick={toastTransferUnavailable}>
            {t('wallet.transfer')}
          </Button>
        </div>
          </>
        )}
      </div>

      <div className="mt-4">
        <Segmented
          ariaLabel={t('wallet.currencySwitch')}
          options={CURRENCY_OPTIONS}
          value="CNY"
          onChange={(value) => {
            // 数据层为单钱包（CNY），USDT 暂未开放：提示后保持 CNY。
            if (value === 'USDT') {
              toast.show({ message: t('wallet.usdtUnavailable'), type: 'info' })
            }
          }}
        />
      </div>

      {summary && wagerRequiredMinor > 0 ? (
        <div className="mt-4 rounded-card bg-surface p-4">
          <Progress
            value={wagerProgressPercent}
            label={t('wallet.wager.title')}
            valueText={`${wagerProgressPercent}%`}
          />
          <p className="mt-2 text-[15px] leading-[20px] text-ink-2">
            {t('wallet.wager.remaining', {
              amount: formatMoney(wagerRemaining, summary.currency),
            })}
          </p>
        </div>
      ) : null}

      <section aria-labelledby="wallet-transactions-title" className="mt-6">
        <h2
          id="wallet-transactions-title"
          className="mb-2 px-1 text-[20px] font-semibold leading-[25px] text-ink"
        >
          {t('wallet.transactions')}
        </h2>

        {transactionsQuery.isPending ? <TransactionSkeleton /> : null}

        {transactionsQuery.isError ? (
          <div className="rounded-card bg-surface">
            <Empty
              variant="error"
              title={t('wallet.tx.error')}
              actionLabel={t('common.retry')}
              onAction={() => {
                void transactionsQuery.refetch()
              }}
            />
          </div>
        ) : null}

        {!transactionsQuery.isPending &&
        !transactionsQuery.isError &&
        grouped.length === 0 ? (
          <div className="rounded-card bg-surface">
            <Empty
              title={t('wallet.tx.empty')}
              description={t('wallet.tx.emptyDescription')}
              actionLabel={t('wallet.tx.goDeposit')}
              onAction={() => navigate('/wallet/deposit')}
            />
          </div>
        ) : null}

        {!transactionsQuery.isPending && !transactionsQuery.isError
          ? grouped.map(({ group, items }) => (
              <div key={group} className="mt-4 first:mt-0">
                <h3 className="mb-1.5 px-1 text-[13px] leading-[18px] text-ink-3">
                  {t(`wallet.group.${group}`)}
                </h3>
                <ul className="overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
                  {items.map((tx) => (
                    <li key={tx.id}>
                      <TxRow tx={tx} />
                    </li>
                  ))}
                </ul>
              </div>
            ))
          : null}
      </section>
    </section>
  )
}
