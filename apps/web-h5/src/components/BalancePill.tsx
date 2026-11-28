import { formatMoney } from '../lib/money/formatMoney'

export function BalancePill({
  amountMinor,
  currency = 'CNY',
}: {
  amountMinor: number
  currency?: string
}) {
  return (
    <div className="flex items-center rounded-pill bg-surface-2 px-3 py-1.5">
      <span className="font-num text-[15px] font-medium text-ink">
        {formatMoney(amountMinor, currency)}
      </span>
    </div>
  )
}
