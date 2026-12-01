import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { useNavigate } from 'react-router-dom'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { DepositChannel, DepositOrderInput, DepositOrderResult } from '../../lib/api'
import { copyText } from '../../lib/clipboard'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { useIntentIdempotencyKey } from './useIntentIdempotencyKey'
import { computeFeeMinor, formatFeeRate, parseYuanToMinor } from './walletFormat'
import { buildDepositAmountSchema, validateWithSchema } from './validation'

const DEPOSIT_STEPS = ['amount', 'channel', 'pending', 'success'] as const
type DepositStep = (typeof DEPOSIT_STEPS)[number]

const STEP_LABEL_KEYS: Record<DepositStep, string> = {
  amount: 'wallet.deposit.step.amount',
  channel: 'wallet.deposit.step.channel',
  pending: 'wallet.deposit.step.pending',
  success: 'wallet.deposit.step.success',
}

const PRESET_YUAN = [100, 500, 1000, 5000, 10000]

type DepositFormValues = { amount: string }

function StepIndicator({ current }: { current: DepositStep }) {
  const currentIndex = DEPOSIT_STEPS.indexOf(current)
  return (
    <ol className="mt-3 flex items-start gap-1.5">
      {DEPOSIT_STEPS.map((step, index) => {
        const done = index < currentIndex
        const active = index === currentIndex
        return (
          <li
            key={step}
            aria-current={active ? 'step' : undefined}
            className="flex min-w-0 flex-1 flex-col items-center gap-1"
          >
            <span
              className={`flex h-6 w-6 items-center justify-center rounded-pill font-num text-[11px] font-semibold ${
                done || active ? 'bg-accent text-white' : 'bg-surface-2 text-ink-3'
              }`}
            >
              {index + 1}
            </span>
            <span
              className={`w-full truncate text-center text-[11px] leading-[13px] ${
                active ? 'text-ink' : 'text-ink-3'
              }`}
            >
              {t(STEP_LABEL_KEYS[step])}
            </span>
          </li>
        )
      })}
    </ol>
  )
}

function ChevronLeftIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      className="h-6 w-6"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M15 5l-7 7 7 7" />
    </svg>
  )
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

function SuccessIcon() {
  return (
    <span className="flex h-16 w-16 items-center justify-center rounded-pill bg-success/15 text-success-text">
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
        <path d="m8 12 3 3 5-6" />
      </svg>
    </span>
  )
}

function ChannelSkeleton() {
  return (
    <div aria-busy="true" className="rounded-card bg-surface px-4 py-4">
      <span className="sr-only">{t('common.loading')}</span>
      <div className="flex flex-col gap-4">
        {Array.from({ length: 4 }, (_, index) => (
          <Skeleton key={index} variant="row" />
        ))}
      </div>
    </div>
  )
}

export default function DepositPage() {
  const navigate = useNavigate()
  const toast = useToast()
  const queryClient = useQueryClient()

  const [step, setStep] = useState<DepositStep>('amount')
  const [amountMinor, setAmountMinor] = useState(0)
  const [channelId, setChannelId] = useState<string | null>(null)
  const [order, setOrder] = useState<DepositOrderResult | null>(null)
  const [confirmedBalanceMinor, setConfirmedBalanceMinor] = useState<number | null>(null)

  const channelsQuery = useQuery({
    queryKey: ['wallet', 'depositChannels'],
    queryFn: api.wallet.listDepositChannels,
    enabled: step === 'channel' || step === 'pending',
  })
  const orderKey = useIntentIdempotencyKey()
  const createOrder = useMutation({
    mutationFn: ({ input, idempotencyKey }: { input: DepositOrderInput; idempotencyKey: string }) =>
      api.wallet.createDepositOrder(input, { idempotencyKey }),
    onSuccess: (result) => {
      if (!result.ok || !result.orderId) {
        toast.show({
          message: t(result.message ?? 'wallet.deposit.error.createFailed'),
          type: 'error',
        })
        return
      }
      // 建单已成功，后续再次充值属于新意图，不能复用当前幂等键。
      orderKey.reset()
      setOrder(result)
      setStep('pending')
    },
    onError: () => {
      toast.show({ message: t('wallet.deposit.error.createFailed'), type: 'error' })
    },
  })

  const confirmOrder = useMutation({
    mutationFn: (orderId: string) => api.wallet.confirmDepositOrder(orderId),
    onSuccess: async (result) => {
      if (!result.ok) {
        toast.show({
          message: t(result.message ?? 'wallet.deposit.error.confirmFailed'),
          type: 'error',
        })
        return
      }
      if (result.status !== 'paid' || result.balanceAfterMinor === undefined) return

      setConfirmedBalanceMinor(result.balanceAfterMinor)
      setStep('success')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['wallet', 'summary'] }),
        queryClient.invalidateQueries({ queryKey: ['wallet', 'transactions'] }),
      ])
    },
    onError: () => {
      toast.show({ message: t('wallet.deposit.error.confirmFailed'), type: 'error' })
    },
  })

  const { register, control, handleSubmit, setValue, formState } = useForm<DepositFormValues>({
    defaultValues: { amount: '' },
    mode: 'onTouched',
  })
  const watchedAmount = useWatch({ control, name: 'amount' })
  const watchedMinor = parseYuanToMinor(watchedAmount)
  const amountError = formState.errors.amount?.message

  const onAmountSubmit = handleSubmit((values) => {
    const minor = parseYuanToMinor(values.amount)
    if (minor === null) return
    setAmountMinor(minor)
    setStep('channel')
  })

  const amountField = register('amount', {
    validate: (value) => validateWithSchema(buildDepositAmountSchema(), value),
  })

  const channels = channelsQuery.data ?? []
  const selectedChannel = channels.find((channel) => channel.id === channelId) ?? null

  const disabledReasonFor = (channel: DepositChannel): string | null => {
    if (channel.currency !== 'CNY') return t('wallet.deposit.currencyUnavailable')
    if (amountMinor < channel.minMinor || amountMinor > channel.maxMinor) {
      return t('wallet.deposit.outOfRange')
    }
    return null
  }

  const selectedDisabledReason = selectedChannel ? disabledReasonFor(selectedChannel) : null

  const feeFor = (channel: DepositChannel) => computeFeeMinor(amountMinor, channel.feeBps)
  const creditedFor = (channel: DepositChannel) => amountMinor - feeFor(channel)
  const feeLabelFor = (channel: DepositChannel) =>
    channel.feeBps <= 0
      ? t('wallet.deposit.feeFree')
      : t('wallet.deposit.feeRateAmount', {
          rate: formatFeeRate(channel.feeBps),
          amount: formatMoney(feeFor(channel), channel.currency),
        })

  const submitChannel = () => {
    if (!selectedChannel || selectedDisabledReason || createOrder.isPending) return
    createOrder.mutate({
      input: { channelId: selectedChannel.id, amountMinor },
      idempotencyKey: orderKey.keyFor(`${selectedChannel.id}:${amountMinor}`),
    })
  }

  const goBack = () => {
    if (step === 'channel') setStep('amount')
    if (step === 'pending') setStep('channel')
  }

  const copyOrderId = async () => {
    const orderId = order?.orderId
    if (!orderId) return
    try {
      if (typeof navigator === 'undefined' || !navigator.clipboard?.writeText) {
        throw new Error('clipboard unavailable')
      }
      await navigator.clipboard.writeText(orderId)
      toast.show({ message: t('wallet.copySuccess'), type: 'success' })
    } catch {
      toast.show({ message: t('wallet.copyFailed'), type: 'error' })
    }
  }

  // 链上自收款分支：仅当建单响应同时带回收款地址与 trc20 网络标记时展示，
  // 法币/第三方通道响应不含这些字段，等待支付 UI 完全不变。
  const onChainOrder =
    order?.payAddress !== undefined && order.chain === 'trc20' ? order : null
  const payAmountMinor =
    onChainOrder?.payAmountMinor !== undefined ? onChainOrder.payAmountMinor : null
  const pendingAmountMinor = payAmountMinor ?? amountMinor
  const pendingCurrency = onChainOrder?.currency ?? 'CNY'

  const copyPayAddress = async () => {
    const address = onChainOrder?.payAddress
    if (!address) return
    const copied = await copyText(address)
    toast.show({
      message: t(copied ? 'wallet.copySuccess' : 'wallet.copyFailed'),
      type: copied ? 'success' : 'error',
    })
  }

  const supportToast = () => {
    toast.show({ message: t('wallet.supportComingSoon'), type: 'info' })
  }

  const markPaid = () => {
    const orderId = order?.orderId
    if (!orderId || confirmOrder.isPending) return
    confirmOrder.mutate(orderId)
  }

  const creditedMinor = selectedChannel
    ? creditedFor(selectedChannel)
    : amountMinor
  const hasStepBack = step === 'channel' || step === 'pending'

  return (
    <section>
      <div className="flex items-center gap-1">
        {hasStepBack ? (
          <button
            type="button"
            onClick={goBack}
            aria-label={t('common.back')}
            className="flex h-11 w-11 shrink-0 items-center justify-center text-accent-text active:opacity-60"
          >
            <ChevronLeftIcon />
          </button>
        ) : null}
        <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.deposit')}</h1>
      </div>

      <StepIndicator current={step} />

      {step === 'amount' ? (
        <form noValidate onSubmit={onAmountSubmit} className="mt-4 space-y-4">
          <div className="rounded-card bg-surface p-4">
            <h2 className="text-[17px] font-semibold leading-[22px] text-ink">
              {t('wallet.deposit.preset')}
            </h2>
            <div className="mt-2 grid grid-cols-3 gap-2">
              {PRESET_YUAN.map((preset) => {
                const presetMinor = preset * 100
                const selected = watchedMinor === presetMinor
                return (
                  <button
                    key={preset}
                    type="button"
                    aria-pressed={selected}
                    onClick={() =>
                      setValue('amount', String(preset), { shouldValidate: true, shouldDirty: true })
                    }
                    className={`h-11 rounded-control border font-num text-[15px] transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
                      selected
                        ? 'border-accent bg-accent/10 text-accent-text'
                        : 'border-separator bg-surface-2 text-ink'
                    }`}
                  >
                    {formatMoney(presetMinor, 'CNY')}
                  </button>
                )
              })}
            </div>

            <div className="mt-4">
              <label
                htmlFor="deposit-amount"
                className="text-[13px] leading-[18px] text-ink-2"
              >
                {t('wallet.deposit.amountLabel')}
              </label>
              <input
                id="deposit-amount"
                type="text"
                inputMode="numeric"
                autoComplete="off"
                placeholder={t('wallet.deposit.amountPlaceholder')}
                aria-invalid={Boolean(amountError)}
                aria-describedby={amountError ? 'deposit-amount-error' : 'deposit-amount-hint'}
                className={`mt-1.5 h-11 w-full rounded-control border bg-surface-2 px-3 font-num text-[17px] text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
                  amountError ? 'border-danger' : 'border-separator'
                }`}
                {...amountField}
              />
              {amountError ? (
                <p
                  id="deposit-amount-error"
                  className="mt-1.5 text-[13px] leading-[18px] text-danger-text"
                >
                  {amountError}
                </p>
              ) : (
                <p
                  id="deposit-amount-hint"
                  className="mt-1.5 text-[13px] leading-[18px] text-ink-3"
                >
                  {t('wallet.deposit.creditHint')}
                </p>
              )}
            </div>

            <div className="mt-4 flex items-center justify-between border-t-[0.5px] border-separator pt-3">
              <span className="text-[15px] leading-[20px] text-ink-2">
                {t('wallet.deposit.creditAmount')}
              </span>
              <span className="font-num text-[17px] font-medium leading-[22px] text-ink">
                {watchedMinor !== null ? formatMoney(watchedMinor, 'CNY') : '—'}
              </span>
            </div>
          </div>

          <Button type="submit" className="w-full">
            {t('wallet.deposit.next')}
          </Button>
        </form>
      ) : null}

      {step === 'channel' ? (
        <div className="mt-4 space-y-4">
          <div className="flex items-center justify-between rounded-card bg-surface px-4 py-3">
            <span className="text-[15px] leading-[20px] text-ink-2">
              {t('wallet.deposit.payAmount')}
            </span>
            <span className="font-num text-[17px] font-medium leading-[22px] text-ink">
              {formatMoney(amountMinor, 'CNY')}
            </span>
          </div>

          {channelsQuery.isPending ? <ChannelSkeleton /> : null}

          {channelsQuery.isError ? (
            <div className="rounded-card bg-surface">
              <Empty
                variant="error"
                title={t('wallet.error.loadFailed')}
                actionLabel={t('common.retry')}
                onAction={() => {
                  void channelsQuery.refetch()
                }}
              />
            </div>
          ) : null}

          {!channelsQuery.isPending && !channelsQuery.isError && channels.length === 0 ? (
            <div className="rounded-card bg-surface">
              <Empty
                title={t('wallet.deposit.channels.empty')}
                actionLabel={t('common.retry')}
                onAction={() => {
                  void channelsQuery.refetch()
                }}
              />
            </div>
          ) : null}

          {!channelsQuery.isPending && !channelsQuery.isError && channels.length > 0 ? (
            <div role="radiogroup" aria-label={t('wallet.channels')} className="space-y-2">
              {channels.map((channel) => {
                const reason = disabledReasonFor(channel)
                const selected = channel.id === channelId
                const disabled = reason !== null || createOrder.isPending
                return (
                  <button
                    key={channel.id}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    disabled={disabled}
                    onClick={() => setChannelId(channel.id)}
                    className={`w-full rounded-card border p-3 text-left transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed ${
                      selected
                        ? 'border-accent bg-accent/5'
                        : 'border-separator bg-surface'
                    } ${disabled ? 'opacity-40' : ''}`}
                  >
                    <span className="flex items-center justify-between gap-2">
                      <span className="text-[17px] font-semibold leading-[22px] text-ink">
                        {channel.name}
                      </span>
                      <RadioMark checked={selected} />
                    </span>
                    <span className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[13px] leading-[18px] text-ink-2">
                      <span>
                        {t('wallet.deposit.fee')}: {feeLabelFor(channel)}
                      </span>
                      <span>{t('wallet.deposit.eta', { minutes: channel.etaMinutes })}</span>
                    </span>
                    <span className="mt-0.5 block text-[13px] leading-[18px] text-ink-3">
                      {t('wallet.deposit.limit', {
                        min: formatMoney(channel.minMinor, channel.currency),
                        max: formatMoney(channel.maxMinor, channel.currency),
                      })}
                    </span>
                    {reason ? (
                      <span className="mt-1 block text-[13px] leading-[18px] text-warning-text">
                        {reason}
                      </span>
                    ) : null}
                    {selected && !reason ? (
                      <span className="mt-1 block text-[13px] leading-[18px] text-ink-2">
                        {t('wallet.deposit.creditAmount')}:{' '}
                        {formatMoney(creditedFor(channel), channel.currency)}
                      </span>
                    ) : null}
                  </button>
                )
              })}
            </div>
          ) : null}

          <div className="flex gap-2">
            <Button
              variant="secondary"
              className="flex-1"
              onClick={() => setStep('amount')}
            >
              {t('wallet.deposit.prev')}
            </Button>
            <Button
              className="flex-1"
              onClick={submitChannel}
              disabled={!selectedChannel || selectedDisabledReason !== null || createOrder.isPending}
            >
              {createOrder.isPending ? t('wallet.deposit.creating') : t('wallet.deposit.submit')}
            </Button>
          </div>
        </div>
      ) : null}

      {step === 'pending' ? (
        <div className="mt-4 space-y-4">
          <div className="rounded-card bg-surface p-4">
            <div className="flex items-center gap-2">
              <span aria-hidden="true" className="h-2 w-2 rounded-pill bg-warning" />
              <h2 className="text-[20px] font-semibold leading-[25px] text-ink">
                {t('wallet.deposit.pending.title')}
              </h2>
            </div>

            <p className="mt-3 text-[13px] leading-[18px] text-ink-3">
              {t('wallet.deposit.pending.amount')}
            </p>
            <p className="font-num text-[34px] font-bold leading-[41px] text-ink">
              {formatMoney(pendingAmountMinor, pendingCurrency)}
            </p>

            <div className="mt-3 border-t-[0.5px] border-separator pt-3">
              <span className="text-[13px] leading-[18px] text-ink-3">
                {t('wallet.deposit.pending.orderId')}
              </span>
              <div className="mt-1 flex items-center gap-2">
                <span className="min-w-0 flex-1 break-all font-num text-[15px] leading-[20px] text-ink">
                  {order?.orderId}
                </span>
                <Button
                  variant="secondary"
                  className="shrink-0"
                  aria-label={t('wallet.copy')}
                  onClick={() => {
                    void copyOrderId()
                  }}
                >
                  {t('wallet.copy')}
                </Button>
              </div>
            </div>

            {onChainOrder ? (
              <div className="mt-3 rounded-control bg-surface-2 p-3">
                <span className="inline-flex items-center rounded-pill bg-accent/10 px-2 py-0.5 text-[12px] font-semibold leading-[16px] text-accent-text">
                  {t('wallet.deposit.pending.chainTrc20')}
                </span>
                <p className="mt-2 text-[13px] leading-[18px] text-ink-3">
                  {t('wallet.deposit.pending.payAddress')}
                </p>
                <div className="mt-1 flex items-center gap-2">
                  <span
                    className="min-w-0 flex-1 break-all font-num text-[15px] leading-[20px] text-ink"
                    data-testid="deposit-pay-address"
                  >
                    {onChainOrder.payAddress}
                  </span>
                  <Button
                    variant="secondary"
                    className="shrink-0"
                    aria-label={t('wallet.deposit.pending.copyAddress')}
                    onClick={() => {
                      void copyPayAddress()
                    }}
                  >
                    {t('wallet.copy')}
                  </Button>
                </div>
                <p className="mt-2 text-[13px] leading-[18px] text-warning-text">
                  {t('wallet.deposit.pending.networkWarning')}
                </p>
              </div>
            ) : null}

            <p className="mt-3 text-[13px] leading-[18px] text-ink-3">
              {t('wallet.deposit.pending.expiry')}
            </p>

            <button
              type="button"
              onClick={supportToast}
              className="mt-2 flex min-h-11 w-full items-center text-[15px] text-accent-text"
            >
              {t('wallet.support')}
            </button>
          </div>

          <Button className="w-full" onClick={markPaid} disabled={confirmOrder.isPending}>
            {confirmOrder.isPending
              ? t('wallet.deposit.pending.confirming')
              : t('wallet.deposit.pending.paid')}
          </Button>
          <Button
            variant="secondary"
            className="w-full"
            onClick={() => setStep('channel')}
            disabled={confirmOrder.isPending}
          >
            {t('wallet.deposit.pending.back')}
          </Button>
        </div>
      ) : null}

      {step === 'success' ? (
        <div aria-live="polite" className="mt-8 flex flex-col items-center">
          <SuccessIcon />
          <h2 className="mt-3 text-[22px] font-bold leading-[28px] text-ink">
            {t('wallet.deposit.success.title')}
          </h2>
          <p className="mt-3 text-[13px] leading-[18px] text-ink-3">
            {t('wallet.deposit.success.amount')}
          </p>
          <p className="font-num text-[34px] font-bold leading-[41px] text-ink">
            {formatMoney(creditedMinor, 'CNY')}
          </p>

          <div className="mt-4 w-full rounded-card bg-surface px-4 py-3">
            <div className="flex items-center justify-between gap-3">
              <span className="text-[15px] leading-[20px] text-ink-2">
                {t('wallet.deposit.success.newBalance')}
              </span>
              <span className="font-num text-[17px] font-medium leading-[22px] text-ink">
                {confirmedBalanceMinor !== null
                  ? formatMoney(confirmedBalanceMinor, 'CNY')
                  : '—'}
              </span>
            </div>
          </div>

          <p className="mt-2 text-center text-[13px] leading-[18px] text-ink-3">
            {t('wallet.deposit.success.mockNote')}
          </p>

          <div className="mt-4 flex w-full flex-col gap-2">
            <Button className="w-full" onClick={() => navigate('/')}>
              {t('wallet.deposit.success.goBet')}
            </Button>
            <Button variant="secondary" className="w-full" onClick={() => navigate('/wallet')}>
              {t('wallet.deposit.success.backToWallet')}
            </Button>
          </div>
        </div>
      ) : null}
    </section>
  )
}
