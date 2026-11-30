/** Integer client money; the Go ledger remains authoritative. */
export interface Money {
  readonly amountMinor: number
  readonly currency: string
}

export interface WireMoney {
  readonly amount_minor: number
  readonly currency: string
}

export function isMoneyMinor(value: Object | undefined): boolean {
  return typeof value === 'number' && Number.isSafeInteger(value)
}

function assertMoneyMinor(value: Object | undefined): void {
  if (!isMoneyMinor(value)) {
    throw new TypeError('Money must be a safe integer in minor units')
  }
}

function currencyScale(currency: string): number {
  switch (currency) {
    case 'CNY':
    case 'USD':
      return 2
    case 'USDT':
      return 6
    case 'BTC':
    case 'ETH':
      return 8
    case 'JPY':
    case 'KRW':
    case 'VND':
      return 0
    default:
      throw new TypeError('Unsupported currency')
  }
}

function groupInteger(digits: string): string {
  const groups: string[] = []
  let cursor = digits.length
  while (cursor > 0) {
    const start = Math.max(0, cursor - 3)
    groups.unshift(digits.slice(start, cursor))
    cursor = start
  }
  return groups.join(',')
}

/** Formats safe integer minor units without floating-point major-unit arithmetic. */
export function formatMoneyMinor(
  amountMinor: number,
  currency: string,
  locale = 'zh-CN',
): string {
  assertMoneyMinor(amountMinor)
  const decimals = currencyScale(currency)
  const negative = amountMinor < 0
  const digits = Math.abs(amountMinor).toString().padStart(decimals + 1, '0')
  const major = decimals === 0 ? digits : digits.slice(0, -decimals)
  const fraction = decimals === 0 ? '' : `.${digits.slice(-decimals)}`
  const grouped = `${groupInteger(major)}${fraction}`

  if (currency === 'USDT' || currency === 'BTC' || currency === 'ETH') {
    return `${negative ? '-' : ''}${grouped} ${currency}`
  }

  const symbol = currency === 'KRW' ? '₩' : currency === 'VND' ? '₫'
    : currency === 'USD' && locale.toLowerCase().startsWith('en') ? '$' : '¥'
  return `${negative ? '-' : ''}${symbol}${grouped}`
}

export function toWireMoney(amountMinor: number, currency: string): WireMoney {
  assertMoneyMinor(amountMinor)
  currencyScale(currency)
  return { amount_minor: amountMinor, currency }
}

export function fromWireMoney(money: Object | null | undefined): Money {
  if (typeof money !== 'object' || money === null || Array.isArray(money)) {
    throw new TypeError('Wire money must be an object')
  }
  const record = money as Record<string, Object>
  const amountMinor = record['amount_minor']
  const currency = record['currency']
  if (!isMoneyMinor(amountMinor) || typeof amountMinor !== 'number' || typeof currency !== 'string') {
    throw new TypeError('Wire money must contain an integer amount and currency')
  }
  currencyScale(currency)
  return { amountMinor, currency }
}
