// 金额格式化唯一入口（03 §9.3）。amountMinor 为整数最小货币单位（分）。
// 规则：法币用 Intl 货币格式（符号 + 千分位），加密货币用数字 + 币种后缀。

const ZERO_DECIMAL_CURRENCIES = new Set(['JPY', 'KRW', 'VND'])
const CRYPTO_CURRENCIES = new Set(['USDT', 'BTC', 'ETH'])

export function decimalsFor(currency: string): number {
  return ZERO_DECIMAL_CURRENCIES.has(currency) ? 0 : 2
}

export function isCrypto(currency: string): boolean {
  return CRYPTO_CURRENCIES.has(currency)
}

export function formatMoney(
  amountMinor: number,
  currency: string,
  locale = 'zh-CN',
): string {
  const decimals = decimalsFor(currency)
  const major = amountMinor / 10 ** decimals

  if (isCrypto(currency)) {
    const num = new Intl.NumberFormat(locale, {
      minimumFractionDigits: decimals,
      maximumFractionDigits: decimals,
    }).format(major)
    return `${num} ${currency}`
  }

  return new Intl.NumberFormat(locale, {
    style: 'currency',
    currency,
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals,
  }).format(major)
}
