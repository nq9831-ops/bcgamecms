// 金额格式化唯一入口（03 §9.3）。amountMinor 为整数最小货币单位（分）。
// 精度以服务端币种刻度为准（fullend-contracts），避免前端与账本口径漂移。

import { CURRENCY_SCALES, formatMoneyMinor } from '@bcgame/fullend-contracts'

const CRYPTO_CURRENCIES = new Set(['USDT', 'BTC', 'ETH'])

export function decimalsFor(currency: string): number {
  return CURRENCY_SCALES[currency] ?? 2
}

export function isCrypto(currency: string): boolean {
  return CRYPTO_CURRENCIES.has(currency)
}

export function formatMoney(
  amountMinor: number,
  currency: string,
  locale = 'zh-CN',
): string {
  return formatMoneyMinor(amountMinor, currency, locale)
}
