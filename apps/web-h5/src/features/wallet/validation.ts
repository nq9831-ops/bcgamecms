// 钱包表单校验：react-hook-form 的 validate 规则复用同一套 Zod schema（03 §12.1）。
// 文案统一走 t()，金额展示统一走 formatMoney。
import { z } from 'zod'
import type { WithdrawMethod } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { parseYuanToMinor } from './walletFormat'

const amountBase = () =>
  z
    .string()
    .trim()
    .min(1, t('wallet.error.required'))
    .regex(/^\d+$/, t('wallet.error.integer'))

/** 充值金额：正整数元、≥1。 */
export function buildDepositAmountSchema() {
  return amountBase().refine((value) => Number(value) >= 1, t('wallet.error.positive'))
}

/** 提现金额：正整数元、>0，并受收款方式限额与可用余额约束（顺序即提示优先级）。 */
export function buildWithdrawAmountSchema(method: WithdrawMethod, availableMinor: number) {
  return amountBase()
    .refine((value) => Number(value) >= 1, t('wallet.error.positive'))
    .refine((value) => {
      const minor = parseYuanToMinor(value)
      return minor !== null && minor >= method.minMinor
    }, t('wallet.withdraw.error.min', { amount: formatMoney(method.minMinor, method.currency) }))
    .refine((value) => {
      const minor = parseYuanToMinor(value)
      return minor !== null && minor <= method.maxMinor
    }, t('wallet.withdraw.error.max', { amount: formatMoney(method.maxMinor, method.currency) }))
    .refine((value) => {
      const minor = parseYuanToMinor(value)
      return minor !== null && minor <= availableMinor
    }, t('wallet.withdraw.error.insufficient'))
}

/** 收款账户提现：服务端限额与费用以提交结果为准，前端先校验正整数与可用余额。 */
export function buildPayeeAmountSchema(availableMinor: number) {
  return amountBase()
    .refine((value) => Number(value) >= 1, t('wallet.error.positive'))
    .refine((value) => {
      const minor = parseYuanToMinor(value)
      return minor !== null && minor <= availableMinor
    }, t('wallet.withdraw.error.insufficient'))
}

/** RHF validate 返回值：校验通过 true，否则返回首条错误文案。 */
export function validateWithSchema(schema: z.ZodType<string>, value: unknown): true | string {
  const result = schema.safeParse(value)
  if (result.success) return true
  return result.error.issues[0]?.message ?? t('wallet.error.required')
}
