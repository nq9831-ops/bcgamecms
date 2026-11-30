import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { Link } from 'react-router-dom'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import type { Payee, WithdrawMethod } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { useIntentIdempotencyKey } from './useIntentIdempotencyKey'
import { parseYuanToMinor } from './walletFormat'
import { buildPayeeAmountSchema, buildWithdrawAmountSchema, validateWithSchema } from './validation'

type WithdrawFormValues = { amount: string; otpCode: string }

type WithdrawReceipt = {
  requestId: string
  amountMinor: number
  feeMinor: number | null
  etaMinutes: number | null
  currency: string
}

function RadioMark({ checked }: { checked: boolean }) {
  return (
    <span
      aria-hidden="true"
      className={`flex h-5 w-5 shrink-0 items-center justify-center rounded-pill border ${
        checked ? 'border-accent bg-accent text-white' : 'border-ink-3 text-transparent'
      }`}
    >
      <svg
        viewBox="0 0 24 24"
        className="h-3 w-3"
        fill="none"
        stroke="currentColor"
        strokeWidth="3"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d="m5 12 5 5 9-9" />
      </svg>
    </span>
  )
}

function ClockIcon() {
  return (
    <span className="flex h-16 w-16 items-center justify-center rounded-pill bg-warning/15 text-warning-text">
      <svg
        aria-hidden="true"
        viewBox="0 0 24 24"
        className="h-8 w-8"
        fill="none"
        stroke="currentColor"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <circle cx="12" cy="12" r="9" />
        <path d="M12 7v5l3 2" />
      </svg>
    </span>
  )
}

function DetailRow({
  label,
  value,
  mono = false,
}: {
  label: string
  value: string
  mono?: boolean
}) {
  return (
    <div className="flex min-h-11 items-center justify-between gap-3 px-4 py-2.5">
      <span className="shrink-0 text-[15px] leading-[20px] text-ink-2">{label}</span>
      <span
        className={`min-w-0 break-all text-right text-[15px] leading-[20px] text-ink ${
          mono ? 'font-num' : ''
        }`}
      >
        {value}
      </span>
    </div>
  )
}

function WithdrawStatus({ receipt }: { receipt: WithdrawReceipt }) {
  return (
    <section>
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.withdraw')}</h1>

      <div aria-live="polite" className="mt-8 flex flex-col items-center">
        <ClockIcon />
        <h2 className="mt-3 text-[22px] font-bold leading-[28px] text-ink">
          {t('wallet.withdraw.status.title')}
        </h2>
        <p className="mt-2 max-w-[300px] text-center text-[15px] leading-[20px] text-ink-2">
          {t('wallet.withdraw.status.desc')}
        </p>
      </div>

      <div className="mt-4 overflow-hidden rounded-card bg-surface [&>*+*]:border-t-[0.5px] [&>*+*]:border-separator">
        <DetailRow
          label={t('wallet.withdraw.status.requestId')}
          value={receipt.requestId}
          mono
        />
        <DetailRow
          label={t('wallet.withdraw.status.amount')}
          value={formatMoney(receipt.amountMinor, receipt.currency)}
        />
        <DetailRow
          label={t('wallet.withdraw.status.fee')}
          value={receipt.feeMinor === null ? '—' : formatMoney(receipt.feeMinor, receipt.currency)}
        />
        <DetailRow
          label={t('wallet.withdraw.status.receive')}
          value={receipt.feeMinor === null ? '—' : formatMoney(receipt.amountMinor - receipt.feeMinor, receipt.currency)}
        />
        <DetailRow
          label={t('wallet.withdraw.status.etaLabel')}
          value={receipt.etaMinutes === null ? '—' : t('wallet.withdraw.status.eta', { minutes: receipt.etaMinutes })}
        />
      </div>

      <div className="mt-4 flex flex-col gap-2">
        <Link
          to="/records"
          className="flex h-11 items-center justify-center rounded-control bg-accent px-4 text-[17px] font-medium text-white transition-opacity hover:opacity-90 active:opacity-80"
        >
          {t('wallet.withdraw.status.records')}
        </Link>
        <Link
          to="/wallet"
          className="flex h-11 items-center justify-center rounded-control border border-separator px-4 text-[17px] font-medium text-ink transition-colors hover:bg-surface-2"
        >
          {t('wallet.withdraw.status.backToWallet')}
        </Link>
      </div>
    </section>
  )
}

function WithdrawForm({
  payees,
  methods,
  availableMinor,
  currency,
  onSubmitted,
}: {
  payees: Payee[]
  methods: WithdrawMethod[]
  availableMinor: number
  currency: string
  onSubmitted: (receipt: WithdrawReceipt) => void
}) {
  const queryClient = useQueryClient()
  const [payeeId, setPayeeId] = useState<string | null>(null)
  const [methodId, setMethodId] = useState<string | null>(null)
  const [submitError, setSubmitError] = useState<string | null>(null)
  const payee = payees.find((item) => item.id === payeeId) ?? payees[0] ?? null
  const method = methods.find((item) => item.id === methodId) ?? methods[0] ?? null

  const submitKey = useIntentIdempotencyKey()
  const submit = useMutation({
    mutationFn: ({
      input,
      idempotencyKey,
    }: {
      input: Parameters<typeof api.wallet.submitWithdraw>[0]
      idempotencyKey: string
    }) => api.wallet.submitWithdraw(input, { idempotencyKey }),
    onSuccess: (result, variables) => {
      if (!result.ok || !result.requestId) {
        setSubmitError(t(result.message ?? 'wallet.withdraw.error.submitFailed'))
        return
      }
      const input = variables.input
      const submittedMethod = input.methodId
        ? methods.find((item) => item.id === input.methodId)
        : undefined
      // 提现单已建成功，下一次提交属于新意图。
      submitKey.reset()
      void queryClient.invalidateQueries({ queryKey: ['wallet', 'summary'] })
      onSubmitted({
        requestId: result.requestId,
        amountMinor: result.amountMinor ?? input.amountMinor,
        feeMinor: result.feeMinor ?? submittedMethod?.feeMinor ?? null,
        etaMinutes: submittedMethod?.etaMinutes ?? null,
        currency: result.currency ?? submittedMethod?.currency ?? currency,
      })
    },
    onError: () => setSubmitError(t('wallet.withdraw.error.submitFailed')),
  })

  const { register, control, handleSubmit, formState } = useForm<WithdrawFormValues>({
    defaultValues: { amount: '', otpCode: '' },
    mode: 'onTouched',
  })
  const watchedAmount = useWatch({ control, name: 'amount' })
  const watchedMinor = parseYuanToMinor(watchedAmount)
  const amountError = formState.errors.amount?.message
  const otpError = submitError === t('auth.error.invalidCode') || submitError === t('auth.error.totpRequired')
    ? submitError
    : null

  const amountField = register('amount', {
    validate: (value) => {
      if (payee) return validateWithSchema(buildPayeeAmountSchema(availableMinor), value)
      if (method) return validateWithSchema(buildWithdrawAmountSchema(method, availableMinor), value)
      return t('wallet.withdraw.methods.empty')
    },
  })

  if (!payee && !method) return null

  const feeMinor = method?.feeMinor ?? null
  const receiveMinor = watchedMinor !== null && feeMinor !== null ? watchedMinor - feeMinor : null
  const displayCurrency = method?.currency ?? currency

  const onSubmit = handleSubmit((values) => {
    const minor = parseYuanToMinor(values.amount)
    if (minor === null || (!payee && !method)) return
    setSubmitError(null)
    const otpCode = values.otpCode.trim()
    const otp = otpCode ? { otpCode } : {}
    if (payee) {
      const payeeMethod = methods.find((item) => item.method === payee.method && item.currency === currency)
      if (!payeeMethod) {
        setSubmitError(t('wallet.error.methodNotFound'))
        return
      }
      const input = { payeeId: payee.id, methodId: payeeMethod.id, amountMinor: minor, ...otp }
      submit.mutate({
        input,
        idempotencyKey: submitKey.keyFor(`${payee.id}:${payeeMethod.id}:${minor}:${currency}`),
      })
    } else if (method) {
      const input = { methodId: method.id, amountMinor: minor, ...otp }
      submit.mutate({
        input,
        idempotencyKey: submitKey.keyFor(`${method.id}:${minor}:${currency}`),
      })
    }
  })

  return (
    <div>
      <div className="mt-4 rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold leading-[22px] text-ink">
          {t('wallet.methods')}
        </h2>
        <div role="radiogroup" aria-label={t('wallet.methods')} className="mt-2 space-y-2">
          {payees.map((item) => {
            const selected = item.id === payee?.id
            return (
              <button
                key={item.id}
                type="button"
                role="radio"
                aria-checked={selected}
                disabled={submit.isPending}
                onClick={() => setPayeeId(item.id)}
                className={`w-full rounded-card border p-3 text-left transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-40 ${
                  selected ? 'border-accent bg-accent/5' : 'border-separator bg-surface-2'
                }`}
              >
                <span className="flex items-center justify-between gap-2">
                  <span className="text-[17px] font-semibold leading-[22px] text-ink">{item.name}</span>
                  <RadioMark checked={selected} />
                </span>
                <span className="mt-1 block font-num text-[13px] leading-[18px] text-ink-2">{item.accountMasked}</span>
                <span className="mt-0.5 block text-[13px] leading-[18px] text-ink-3">
                  {t(`payees.method.${item.method}`)} · {t(item.verified ? 'payees.verified' : 'payees.unverified')}
                </span>
              </button>
            )
          })}
          {methods.map((item) => {
            const selected = item.id === method?.id
            return (
              <button
                key={item.id}
                type="button"
                role="radio"
                aria-checked={selected}
                disabled={submit.isPending}
                onClick={() => setMethodId(item.id)}
                className={`w-full rounded-card border p-3 text-left transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-40 ${
                  selected ? 'border-accent bg-accent/5' : 'border-separator bg-surface-2'
                }`}
              >
                <span className="flex items-center justify-between gap-2">
                  <span className="text-[17px] font-semibold leading-[22px] text-ink">{item.name}</span>
                  <RadioMark checked={selected} />
                </span>
                <span className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[13px] leading-[18px] text-ink-2">
                  <span>{t('wallet.withdraw.fee')}: {formatMoney(item.feeMinor, item.currency)}</span>
                  <span>{t('wallet.withdraw.eta', { minutes: item.etaMinutes })}</span>
                </span>
                <span className="mt-0.5 block text-[13px] leading-[18px] text-ink-3">
                  {t('wallet.withdraw.limit', {
                    min: formatMoney(item.minMinor, item.currency),
                    max: formatMoney(item.maxMinor, item.currency),
                  })}
                </span>
              </button>
            )
          })}
        </div>
      </div>

      <form noValidate onSubmit={onSubmit} className="mt-4 rounded-card bg-surface p-4">
        <div className="flex items-center justify-between gap-3">
          <label htmlFor="withdraw-amount" className="text-[13px] leading-[18px] text-ink-2">
            {t('wallet.withdraw.amountLabel')}
          </label>
          <span className="font-num text-[13px] leading-[18px] text-ink-3">
            {t('wallet.withdraw.available', {
              amount: formatMoney(availableMinor, currency),
            })}
          </span>
        </div>
        <input
          id="withdraw-amount"
          type="text"
          inputMode="numeric"
          autoComplete="off"
          placeholder={t('wallet.withdraw.amountPlaceholder')}
          aria-invalid={Boolean(amountError)}
          aria-describedby={amountError ? 'withdraw-amount-error' : undefined}
          className={`mt-1.5 h-11 w-full rounded-control border bg-surface-2 px-3 font-num text-[17px] text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
            amountError ? 'border-danger' : 'border-separator'
          }`}
          {...amountField}
        />
        {amountError ? (
          <p id="withdraw-amount-error" className="mt-1.5 text-[13px] leading-[18px] text-danger-text">
            {amountError}
          </p>
        ) : null}

        <div className="mt-3 border-t-[0.5px] border-separator pt-3">
          <label htmlFor="withdraw-otp" className="text-[13px] leading-[18px] text-ink-2">
            {t('wallet.withdraw.otpLabel')}
          </label>
          <input
            id="withdraw-otp"
            type="text"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            placeholder={t('wallet.withdraw.otpPlaceholder')}
            aria-invalid={Boolean(otpError)}
            aria-describedby={otpError ? 'withdraw-otp-error' : undefined}
            className={`mt-1.5 h-11 w-full rounded-control border bg-surface-2 px-3 font-num text-[17px] tracking-[0.2em] text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              otpError ? 'border-danger' : 'border-separator'
            }`}
            {...register('otpCode')}
          />
        </div>

        <div className="mt-3 space-y-1.5 border-t-[0.5px] border-separator pt-3">
          <div className="flex items-center justify-between gap-3">
            <span className="text-[15px] leading-[20px] text-ink-2">
              {t('wallet.withdraw.fee')}
            </span>
            <span className="font-num text-[15px] leading-[20px] text-ink">
              {feeMinor === null ? '—' : formatMoney(feeMinor, displayCurrency)}
            </span>
          </div>
          <div className="flex items-center justify-between gap-3">
            <span className="text-[15px] leading-[20px] text-ink-2">
              {t('wallet.withdraw.receive')}
            </span>
            <span className="font-num text-[17px] font-medium leading-[22px] text-ink">
              {receiveMinor !== null && receiveMinor > 0
                ? formatMoney(receiveMinor, displayCurrency)
                : '—'}
            </span>
          </div>
        </div>

        {submitError ? (
          <p id={otpError ? 'withdraw-otp-error' : undefined} role="alert" className="mt-3 text-[14px] text-danger-text">
            {submitError}
          </p>
        ) : null}

        <Button type="submit" className="mt-4 w-full" disabled={submit.isPending}>
          {submit.isPending ? t('wallet.withdraw.submitting') : t('wallet.withdraw.submit')}
        </Button>
      </form>
    </div>
  )
}

function WithdrawSkeleton() {
  return (
    <div aria-busy="true" className="mt-4 rounded-card bg-surface px-4 py-4">
      <span className="sr-only">{t('common.loading')}</span>
      <Skeleton lines={2} />
      <div className="mt-4">
        <Skeleton variant="row" />
      </div>
      <div className="mt-4">
        <Skeleton variant="row" />
      </div>
    </div>
  )
}

export default function WithdrawPage() {
  const mockFallback = (import.meta.env.VITE_USE_MOCK ?? String(import.meta.env.DEV)) !== 'false'
  const payeesQuery = useQuery({ queryKey: ['wallet', 'payees'], queryFn: api.wallet.listPayees })
  const methodsQuery = useQuery({
    queryKey: ['wallet', 'withdrawMethods'],
    queryFn: api.wallet.listWithdrawMethods,
  })
  const summaryQuery = useQuery({
    queryKey: ['wallet', 'summary'],
    queryFn: api.wallet.getSummary,
  })
  const [receipt, setReceipt] = useState<WithdrawReceipt | null>(null)

  if (receipt) return <WithdrawStatus receipt={receipt} />

  const loading = payeesQuery.isPending || summaryQuery.isPending || methodsQuery.isPending
  const payeesUnavailable = payeesQuery.isError || payeesQuery.data?.length === 0
  const useLegacyMethods = mockFallback && payeesUnavailable
  const failed = summaryQuery.isError || (!mockFallback && payeesQuery.isError) || methodsQuery.isError
  const summary = summaryQuery.data
  const payees = payeesQuery.data ?? []
  // 数据层为单钱包：只展示与钱包币种一致的旧收款方式（跨币种兑换为已知缺口）。
  const methods = payees.length > 0 || useLegacyMethods
    ? (methodsQuery.data ?? []).filter((item) => item.currency === summary?.currency)
    : []
  const canSubmit = payees.length > 0 || methods.length > 0

  const retry = () => {
    void payeesQuery.refetch()
    void summaryQuery.refetch()
    void methodsQuery.refetch()
  }

  return (
    <section>
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.withdraw')}</h1>
      <Link to="/wallet/payees" className="mt-2 inline-block text-[14px] text-accent-text">
        {t('payees.manage')}
      </Link>

      {loading ? <WithdrawSkeleton /> : null}

      {!loading && failed ? (
        <div className="mt-4 rounded-card bg-surface">
          <Empty variant="error" title={t('wallet.error.loadFailed')} actionLabel={t('common.retry')} onAction={retry} />
        </div>
      ) : null}

      {!loading && !failed && payeesUnavailable ? (
        <div className="mt-4 rounded-card bg-surface">
          <Empty title={t('payees.empty')} />
        </div>
      ) : null}

      {!loading && !failed && summary && canSubmit ? (
        <WithdrawForm
          payees={payees}
          methods={methods}
          availableMinor={summary.availableMinor}
          currency={summary.currency}
          onSubmitted={setReceipt}
        />
      ) : null}
    </section>
  )
}
