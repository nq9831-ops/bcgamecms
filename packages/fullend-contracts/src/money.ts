import type { Currency, Money, MoneyMinor, WireMoney } from './types.ts'

const CRYPTO_CURRENCIES = new Set(['USDT', 'BTC', 'ETH'])
const NUMERIC_PARTS = new Set(['integer', 'group', 'decimal', 'fraction'])

/** Authoritative minor-unit scales; CNY/USD/USDT are seeded by the Go ledger. */
export const CURRENCY_SCALES: Readonly<Record<string, number>> = {
  CNY: 2,
  USD: 2,
  USDT: 6,
  BTC: 8,
  ETH: 8,
  JPY: 0,
  KRW: 0,
  VND: 0,
}

export function isMoneyMinor(value: unknown): value is MoneyMinor {
  return typeof value === 'number' && Number.isSafeInteger(value)
}

function assertMoneyMinor(value: unknown): asserts value is MoneyMinor {
  if (!isMoneyMinor(value)) {
    throw new TypeError('Money must be a safe integer in minor units')
  }
}

function decimalsFor(currency: string): number {
  return CURRENCY_SCALES[currency] ?? 2
}

export function toWireMoney(amountMinor: MoneyMinor, currency: Currency): WireMoney {
  assertMoneyMinor(amountMinor)
  return { amount_minor: amountMinor, currency }
}

export function fromWireMoney(money: WireMoney): Money {
  assertMoneyMinor(money.amount_minor)
  return { amountMinor: money.amount_minor, currency: money.currency }
}

// Intl 构造开销较大且页面高频渲染，按 locale/币种复用实例。
const groupFormats = new Map<string, Intl.NumberFormat>()
const currencyAffixes = new Map<string, { prefix: string; suffix: string }>()

function formatGroupedInteger(value: bigint, locale: string): string {
  let formatter = groupFormats.get(locale)
  if (!formatter) {
    formatter = new Intl.NumberFormat(locale, { maximumFractionDigits: 0, useGrouping: true })
    groupFormats.set(locale, formatter)
  }
  return formatter.format(value)
}

function affixesFor(currency: string, locale: string): { prefix: string; suffix: string } {
  const key = `${locale}|${currency}`
  let affixes = currencyAffixes.get(key)
  if (!affixes) {
    const parts = new Intl.NumberFormat(locale, {
      style: 'currency',
      currency,
      currencyDisplay: 'narrowSymbol',
    }).formatToParts(0)
    const firstNumericPart = parts.findIndex((part) => NUMERIC_PARTS.has(part.type))
    const lastNumericPart = parts.reduce(
      (last, part, index) => NUMERIC_PARTS.has(part.type) ? index : last,
      firstNumericPart,
    )
    affixes = {
      prefix: parts.slice(0, firstNumericPart).map((part) => part.value).join(''),
      suffix: parts.slice(lastNumericPart + 1).map((part) => part.value).join(''),
    }
    currencyAffixes.set(key, affixes)
  }
  return affixes
}

function formatFiat(amount: string, currency: string, locale: string, negative: boolean): string {
  const { prefix, suffix } = affixesFor(currency, locale)
  return `${negative ? '-' : ''}${prefix}${amount}${suffix}`
}

/** Formats integer minor units without converting the stored amount to floating point. */
export function formatMoneyMinor(
  amountMinor: MoneyMinor,
  currency: string,
  locale = 'zh-CN',
): string {
  assertMoneyMinor(amountMinor)
  const decimals = decimalsFor(currency)
  const negative = amountMinor < 0
  const digits = BigInt(Math.abs(amountMinor)).toString().padStart(decimals + 1, '0')
  const major = decimals === 0 ? digits : digits.slice(0, -decimals)
  const fraction = decimals === 0 ? '' : `.${digits.slice(-decimals)}`
  const grouped = `${formatGroupedInteger(BigInt(major), locale)}${fraction}`

  if (CRYPTO_CURRENCIES.has(currency)) {
    return `${negative ? '-' : ''}${grouped} ${currency}`
  }
  return formatFiat(grouped, currency, locale, negative)
}
