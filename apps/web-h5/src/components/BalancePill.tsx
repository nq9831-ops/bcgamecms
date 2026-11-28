export function BalancePill({
  amount,
  currency = 'CNY',
}: {
  amount: string
  currency?: string
}) {
  return (
    <div className="flex items-center gap-1 rounded-pill bg-surface-2 px-3 py-1.5">
      <span className="font-num text-[15px] font-medium text-ink">¥{amount}</span>
      <span className="text-[11px] text-ink-3">{currency}</span>
    </div>
  )
}
