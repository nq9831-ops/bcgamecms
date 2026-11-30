const ZERO_DECIMAL = new Set(['JPY', 'KRW', 'VND'])
// 与 fullend-contracts 的 CURRENCY_SCALES 保持一致：加密币按服务端精度展示。
const CRYPTO_SCALE: Record<string, number> = { USDT: 6, USDC: 2, BTC: 8, ETH: 8 }

export function decimalsFor(currency: string) {
  const normalized = currency.toUpperCase()
  if (CRYPTO_SCALE[normalized] !== undefined) return CRYPTO_SCALE[normalized]!
  if (ZERO_DECIMAL.has(normalized)) return 0
  try {
    return new Intl.NumberFormat('en', { style: 'currency', currency: normalized }).resolvedOptions().maximumFractionDigits ?? 2
  } catch {
    return 2
  }
}

export function formatMoney(amountMinor: number, currency: string) {
  const normalized = currency.toUpperCase()
  const scale = 10 ** decimalsFor(normalized)
  const value = amountMinor / scale
  try {
    if (CRYPTO_SCALE[normalized] !== undefined) {
      return `${new Intl.NumberFormat('zh-CN', { minimumFractionDigits: decimalsFor(normalized), maximumFractionDigits: decimalsFor(normalized) }).format(value)} ${normalized}`
    }
    return new Intl.NumberFormat('zh-CN', {
      style: 'currency',
      currency: normalized,
      minimumFractionDigits: decimalsFor(normalized),
      maximumFractionDigits: decimalsFor(normalized),
    }).format(value)
  } catch {
    return `${value.toFixed(decimalsFor(normalized))} ${normalized}`
  }
}

export function formatDate(value?: string | null) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  const pad = (part: number) => String(part).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

export function today() {
  return new Date().toISOString().slice(0, 10)
}
