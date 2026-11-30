// 负责任博彩自助页（CMP-020~028，spec §10.1）：状态卡、限额（设置/待生效撤销）、
// 冷静期、自我排除（输入 SELF-EXCLUSION 二次确认）、日/周/月统计、求助资源与提醒。
// 金额输入按币种刻度转整数 minor，时长输入按分钟转秒；限制态文案以服务端错误码为准。
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { useMemo, useState, type FormEvent } from 'react'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Sheet } from '../../components/Sheet'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type {
  CoolingOffDuration,
  Currency,
  ResponsibleLimitKind,
  ResponsibleLimitPeriod,
  ResponsiblePending,
  SelfExclusionDuration,
} from '../../lib/api'
import { responsibleErrorKey } from '../../lib/api/http/endpoints'
import { t } from '../../lib/i18n'
import { decimalsFor, formatMoney } from '../../lib/money/formatMoney'
import { formatDateTime } from '../../lib/time/format'
import { ResponsibleReminderBanner } from './ResponsibleReminderBanner'

// 玩家端权威币种集合（lib/api/types.ts 的 Currency）；后台 ResponsiblePage 的
// CURRENCIES 必须与此完全一致，两端页面测试都断言这份清单。
const CURRENCIES: Currency[] = ['CNY', 'USDT', 'BTC']

const KIND_OPTIONS: ReadonlyArray<{ value: ResponsibleLimitKind; labelKey: string }> = [
  { value: 1, labelKey: 'responsible.kind.1' },
  { value: 2, labelKey: 'responsible.kind.2' },
  { value: 3, labelKey: 'responsible.kind.3' },
  { value: 4, labelKey: 'responsible.kind.4' },
  { value: 5, labelKey: 'responsible.kind.5' },
]

const COOLING_OPTIONS: ReadonlyArray<{ value: CoolingOffDuration; labelKey: string }> = [
  { value: '24h', labelKey: 'responsible.cooling.24h' },
  { value: '7d', labelKey: 'responsible.cooling.7d' },
  { value: '30d', labelKey: 'responsible.cooling.30d' },
]

const EXCLUSION_OPTIONS: ReadonlyArray<{ value: SelfExclusionDuration; labelKey: string }> = [
  { value: '6m', labelKey: 'responsible.exclusion.6m' },
  { value: '1y', labelKey: 'responsible.exclusion.1y' },
  { value: 'permanent', labelKey: 'responsible.exclusion.permanent' },
]

const EXCLUSION_CONFIRM_PHRASE = 'SELF-EXCLUSION'

function periodsForKind(kind: ResponsibleLimitKind): ResponsibleLimitPeriod[] {
  if (kind === 4) return [4]
  if (kind === 5) return [1]
  return [1, 2, 3]
}

function isDurationKind(kind: number): boolean {
  return kind === 4 || kind === 5
}

/** 「元」整数输入按币种刻度转整数 minor（禁止浮点累积）。 */
function parseMoneyToMinor(value: string, currency: string): number | null {
  const trimmed = value.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const major = Number(trimmed)
  if (!Number.isSafeInteger(major)) return null
  const minor = major * 10 ** decimalsFor(currency)
  return Number.isSafeInteger(minor) ? minor : null
}

/** 分钟整数输入转秒（网关时长限额范围 300..86400 秒）。 */
function parseMinutesToSeconds(value: string): number | null {
  const trimmed = value.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const minutes = Number(trimmed)
  if (!Number.isSafeInteger(minutes)) return null
  const seconds = minutes * 60
  return Number.isSafeInteger(seconds) ? seconds : null
}

function valueLabel(kind: ResponsibleLimitKind, period: ResponsibleLimitPeriod): string {
  if (kind === 4) return t('responsible.limit.sessionValue')
  if (kind === 5) return t('responsible.limit.dailyValue')
  return t('responsible.limit.valueLabel', {
    kind: t(`responsible.kind.${kind}`),
    period: t(`responsible.period.${period}`),
  })
}

function formatLimitValue(kind: number, value: number, currency: string): string {
  if (isDurationKind(kind)) return `${Math.round(value / 60)} ${t('responsible.limit.minutes')}`
  return formatMoney(value, currency)
}

function formatSeconds(seconds: number): string {
  return `${Math.round(seconds / 60)} ${t('responsible.limit.minutes')}`
}

type LimitRow = {
  kind: number
  period: number
  current: number | null
  remaining: number | null
  pending: ResponsiblePending | null
}

export default function ResponsiblePage() {
  const queryClient = useQueryClient()
  const { show } = useToast()

  const [currency, setCurrency] = useState<Currency>('CNY')
  const statusQuery = useQuery({
    queryKey: ['responsible', 'status', currency],
    queryFn: () => api.responsible.getStatus(currency),
    placeholderData: keepPreviousData,
  })
  const statsQuery = useQuery({
    queryKey: ['responsible', 'stats', currency],
    queryFn: () => api.responsible.getStats(currency),
    placeholderData: keepPreviousData,
  })
  const status = statusQuery.data
  const stats = statsQuery.data

  const [kind, setKind] = useState<ResponsibleLimitKind>(1)
  const [period, setPeriod] = useState<ResponsibleLimitPeriod>(1)
  const [value, setValue] = useState('')
  const [limitMessage, setLimitMessage] = useState<string | null>(null)
  const [limitError, setLimitError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  const [coolingChoice, setCoolingChoice] = useState<CoolingOffDuration | null>(null)
  const [exclusionChoice, setExclusionChoice] = useState<SelfExclusionDuration | null>(null)
  const [confirmText, setConfirmText] = useState('')
  const [actionError, setActionError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['responsible'] })

  const rows = useMemo<LimitRow[]>(() => {
    const map = new Map<string, LimitRow>()
    for (const limit of status?.limits ?? []) {
      map.set(`${limit.kind}|${limit.period}`, {
        kind: limit.kind, period: limit.period, current: limit.value, remaining: limit.remaining, pending: null,
      })
    }
    for (const pending of status?.pending ?? []) {
      const key = `${pending.kind}|${pending.period}`
      const existing = map.get(key)
      if (existing) existing.pending = pending
      else map.set(key, { kind: pending.kind, period: pending.period, current: null, remaining: null, pending })
    }
    return [...map.values()].sort((a, b) => a.kind - b.kind || a.period - b.period)
  }, [status])

  const restriction = useMemo(() => {
    const active = status?.restrictions ?? []
    return active.find((item) => item.kind === 2) ?? active.find((item) => item.kind === 1) ?? null
  }, [status])

  const handleKindChange = (next: ResponsibleLimitKind) => {
    setKind(next)
    const available = periodsForKind(next)
    if (!available.includes(period)) setPeriod(available[0]!)
    setLimitMessage(null)
    setLimitError(null)
  }

  const submitLimit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const minor = isDurationKind(kind) ? parseMinutesToSeconds(value) : parseMoneyToMinor(value, currency)
    if (minor === null) {
      setLimitError(t('responsible.limit.invalidValue'))
      setLimitMessage(null)
      return
    }
    setSaving(true)
    setLimitError(null)
    setLimitMessage(null)
    try {
      const result = await api.responsible.setLimit({ currency, kind, period, value: minor })
      if (result.pending && result.change) {
        setLimitMessage(t('responsible.limit.pendingHint', { time: formatDateTime(result.change.effectiveAtMs) }))
      } else {
        setLimitMessage(t('responsible.limit.effective'))
      }
      setValue('')
      refresh()
    } catch (error) {
      setLimitError(t(responsibleErrorKey(error)))
    } finally {
      setSaving(false)
    }
  }

  const removeLimit = async () => {
    setSaving(true)
    setLimitError(null)
    setLimitMessage(null)
    try {
      const result = await api.responsible.setLimit({ currency, kind, period, value: null })
      setLimitMessage(
        result.pending && result.change
          ? t('responsible.limit.pendingHint', { time: formatDateTime(result.change.effectiveAtMs) })
          : t('responsible.limit.effective'),
      )
      refresh()
    } catch (error) {
      setLimitError(t(responsibleErrorKey(error)))
    } finally {
      setSaving(false)
    }
  }

  const cancelPending = async (id: string) => {
    try {
      await api.responsible.cancelLimitChange(id)
      refresh()
    } catch (error) {
      show({ message: t(responsibleErrorKey(error)), type: 'error' })
    }
  }

  const confirmCooling = async () => {
    if (!coolingChoice) return
    setBusy(true)
    setActionError(null)
    try {
      await api.responsible.startCoolingOff(coolingChoice)
      setCoolingChoice(null)
      refresh()
      show({ message: t('responsible.cooling.done'), type: 'success' })
    } catch (error) {
      setActionError(t(responsibleErrorKey(error)))
    } finally {
      setBusy(false)
    }
  }

  const confirmExclusion = async () => {
    if (!exclusionChoice || confirmText !== EXCLUSION_CONFIRM_PHRASE) return
    setBusy(true)
    setActionError(null)
    try {
      await api.responsible.startSelfExclusion(exclusionChoice)
      setExclusionChoice(null)
      setConfirmText('')
      refresh()
      show({ message: t('responsible.exclusion.done'), type: 'success' })
    } catch (error) {
      setActionError(t(responsibleErrorKey(error)))
    } finally {
      setBusy(false)
    }
  }

  if (statusQuery.isPending) {
    return <div aria-busy="true"><Skeleton lines={5} /></div>
  }
  if (statusQuery.isError || !status) {
    return (
      <Empty
        variant="error"
        title={t('responsible.error.generic')}
        actionLabel={t('common.retry')}
        onAction={() => void statusQuery.refetch()}
      />
    )
  }

  const statusKey = restriction
    ? restriction.kind === 2 ? 'responsible.status.selfExcluded' : 'responsible.status.cooling'
    : 'responsible.status.none'

  return (
    <section className="space-y-4">
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.responsible')}</h1>
      <p className="text-[13px] leading-[18px] text-ink-2">{t('responsible.intro')}</p>

      <div>
        <label htmlFor="rg-currency" className="block text-[15px] font-medium text-ink">
          {t('responsible.currency')}
        </label>
        <select
          id="rg-currency"
          value={currency}
          onChange={(event) => {
            setCurrency(event.target.value as Currency)
            setLimitMessage(null)
            setLimitError(null)
          }}
          className="mt-1 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
        >
          {CURRENCIES.map((item) => <option key={item} value={item}>{item}</option>)}
        </select>
      </div>

      <ResponsibleReminderBanner reminders={status.reminders} />

      {/* 状态卡 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.status.title')}</h2>
        <p className="mt-1 text-[15px] font-medium text-ink" aria-live="polite">{t(statusKey)}</p>
        {restriction ? (
          <p className="mt-0.5 text-[13px] text-ink-2">
            {restriction.endsAtMs === null
              ? t('responsible.status.permanent')
              : t('responsible.status.until', { time: formatDateTime(restriction.endsAtMs) })}
          </p>
        ) : null}
        {status.marketingBlocked ? (
          <p className="mt-1 text-[13px] text-ink-3">{t('responsible.status.marketingBlocked')}</p>
        ) : null}

        <h3 className="mt-3 text-[13px] font-medium text-ink-3">{t('responsible.usage.title')}</h3>
        <dl className="mt-1 grid grid-cols-2 gap-x-4 gap-y-1 text-[14px]">
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.deposits')}</dt>
            <dd className="font-num text-ink">{formatMoney(status.usage.depositsMinor, currency)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.wagers')}</dt>
            <dd className="font-num text-ink">{formatMoney(status.usage.wagersMinor, currency)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.net')}</dt>
            <dd className="font-num text-ink">{formatMoney(status.usage.netMinor, currency)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.loss')}</dt>
            <dd className="font-num text-ink">{formatMoney(status.usage.lossMinor, currency)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.session')}</dt>
            <dd className="font-num text-ink">{formatSeconds(status.usage.sessionSeconds)}</dd>
          </div>
          <div className="flex justify-between gap-2">
            <dt className="text-ink-2">{t('responsible.usage.daily')}</dt>
            <dd className="font-num text-ink">{formatSeconds(status.usage.dailySeconds)}</dd>
          </div>
        </dl>
      </div>

      {/* 限额 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.limit.title')}</h2>
        <form noValidate onSubmit={submitLimit} className="mt-3 space-y-3">
          <div className="flex gap-3">
            <div className="flex-1">
              <label htmlFor="rg-limit-kind" className="block text-[13px] text-ink-2">
                {t('responsible.limit.kind')}
              </label>
              <select
                id="rg-limit-kind"
                value={kind}
                onChange={(event) => handleKindChange(Number(event.target.value) as ResponsibleLimitKind)}
                className="mt-1 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[15px] text-ink"
              >
                {KIND_OPTIONS.map((option) => (
                  <option key={option.value} value={option.value}>{t(option.labelKey)}</option>
                ))}
              </select>
            </div>
            <div className="flex-1">
              <label htmlFor="rg-limit-period" className="block text-[13px] text-ink-2">
                {t('responsible.limit.period')}
              </label>
              <select
                id="rg-limit-period"
                value={period}
                onChange={(event) => setPeriod(Number(event.target.value) as ResponsibleLimitPeriod)}
                className="mt-1 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[15px] text-ink"
              >
                {periodsForKind(kind).map((item) => (
                  <option key={item} value={item}>{t(`responsible.period.${item}`)}</option>
                ))}
              </select>
            </div>
          </div>
          <div>
            <label htmlFor="rg-limit-value" className="block text-[13px] text-ink-2">
              {valueLabel(kind, period)}
              {isDurationKind(kind) ? `（${t('responsible.limit.minutes')}）` : ''}
            </label>
            <input
              id="rg-limit-value"
              inputMode="numeric"
              value={value}
              onChange={(event) => setValue(event.target.value.replace(/[^\d]/g, ''))}
              className="mt-1 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 font-num text-[17px] text-ink"
            />
          </div>
          {limitMessage ? <p role="status" className="text-[14px] text-success-text">{limitMessage}</p> : null}
          {limitError ? <p role="alert" className="text-[14px] text-danger-text">{limitError}</p> : null}
          <div className="flex gap-3">
            <Button type="submit" className="flex-1" disabled={saving}>{t('responsible.limit.save')}</Button>
            <Button type="button" variant="secondary" className="flex-1" disabled={saving} onClick={() => void removeLimit()}>
              {t('responsible.limit.remove')}
            </Button>
          </div>
        </form>

        {rows.length === 0 ? (
          <p className="mt-3 text-[14px] text-ink-3">{t('responsible.limit.empty')}</p>
        ) : (
          <ul className="mt-3 divide-y-[0.5px] divide-separator">
            {rows.map((row) => (
              <li key={`${row.kind}|${row.period}`} className="py-2.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[15px] font-medium text-ink">
                    {t(`responsible.kind.${row.kind}`)} · {t(`responsible.period.${row.period}`)}
                  </span>
                  <span className="font-num text-[14px] text-ink-2">
                    {t('responsible.limit.current')}:{' '}
                    {row.current === null ? t('responsible.limit.unset') : formatLimitValue(row.kind, row.current, currency)}
                  </span>
                </div>
                {row.remaining !== null ? (
                  <div className="mt-0.5 flex items-center justify-end gap-1.5">
                    <span className="text-[13px] text-ink-3">{t('responsible.limit.remaining')}:</span>
                    <span className={`font-num text-[13px] ${row.remaining <= 0 ? 'text-danger-text' : 'text-ink-3'}`}>
                      {row.remaining < 0 ? t('responsible.limit.over') : formatLimitValue(row.kind, row.remaining, currency)}
                    </span>
                  </div>
                ) : null}
                {row.pending ? (
                  <div className="mt-1 flex items-center justify-between gap-2">
                    <span className="text-[13px] text-warning-text">
                      {t('responsible.limit.pending')}:{' '}
                      {row.pending.value === null
                        ? t('responsible.limit.remove')
                        : formatLimitValue(row.kind, row.pending.value, currency)}
                      {' · '}
                      {t('responsible.limit.pendingHint', { time: formatDateTime(row.pending.effectiveAtMs) })}
                    </span>
                    <Button
                      variant="ghost"
                      className="h-9 shrink-0 px-2 text-[13px]"
                      onClick={() => void cancelPending(row.pending!.id)}
                    >
                      {t('responsible.limit.cancel')}
                    </Button>
                  </div>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </div>

      {/* 冷静期 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.cooling.title')}</h2>
        <p className="mt-1 text-[13px] leading-[18px] text-ink-2">{t('responsible.cooling.description')}</p>
        <div className="mt-3 flex gap-2">
          {COOLING_OPTIONS.map((option) => (
            <Button
              key={option.value}
              variant="secondary"
              className="flex-1"
              onClick={() => {
                setActionError(null)
                setCoolingChoice(option.value)
              }}
            >
              {t(option.labelKey)}
            </Button>
          ))}
        </div>
      </div>

      {/* 自我排除 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.exclusion.title')}</h2>
        <p className="mt-1 text-[13px] leading-[18px] text-ink-2">{t('responsible.exclusion.description')}</p>
        <div className="mt-3 flex gap-2">
          {EXCLUSION_OPTIONS.map((option) => (
            <Button
              key={option.value}
              variant="danger"
              className="flex-1"
              onClick={() => {
                setActionError(null)
                setConfirmText('')
                setExclusionChoice(option.value)
              }}
            >
              {t(option.labelKey)}
            </Button>
          ))}
        </div>
      </div>

      {/* 统计 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.stats.title')}</h2>
        <div className="mt-3 grid grid-cols-3 gap-3">
          {([
            ['responsible.stats.day', stats?.day],
            ['responsible.stats.week', stats?.week],
            ['responsible.stats.month', stats?.month],
          ] as const).map(([labelKey, period]) => (
            <div key={labelKey}>
              <h3 className="text-[13px] font-medium text-ink-3">{t(labelKey)}</h3>
              <dl className="mt-1 space-y-0.5 text-[12px]">
                <div className="flex justify-between gap-1">
                  <dt className="text-ink-2">{t('responsible.usage.deposits')}</dt>
                  <dd className="font-num text-ink">{formatMoney(period?.depositsMinor ?? 0, currency)}</dd>
                </div>
                <div className="flex justify-between gap-1">
                  <dt className="text-ink-2">{t('responsible.usage.wagers')}</dt>
                  <dd className="font-num text-ink">{formatMoney(period?.wagersMinor ?? 0, currency)}</dd>
                </div>
                <div className="flex justify-between gap-1">
                  <dt className="text-ink-2">{t('responsible.usage.net')}</dt>
                  <dd className="font-num text-ink">{formatMoney(period?.netMinor ?? 0, currency)}</dd>
                </div>
                <div className="flex justify-between gap-1">
                  <dt className="text-ink-2">{t('responsible.usage.loss')}</dt>
                  <dd className="font-num text-ink">{formatMoney(period?.lossMinor ?? 0, currency)}</dd>
                </div>
              </dl>
            </div>
          ))}
        </div>
      </div>

      {/* 求助资源 */}
      <div className="rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('responsible.help.title')}</h2>
        <p className="mt-1 text-[13px] leading-[18px] text-ink-2">{t('responsible.help.description')}</p>
        <ul className="mt-2 space-y-1.5">
          {status.help.map((resource) => (
            <li key={resource.label} className="text-[14px]">
              {resource.url ? (
                <a href={resource.url} target="_blank" rel="noreferrer" className="font-medium text-accent-text">
                  {resource.label}
                </a>
              ) : (
                <span className="font-medium text-ink">{resource.label}</span>
              )}
              {resource.phone ? <span className="ml-2 font-num text-ink-2">{resource.phone}</span> : null}
            </li>
          ))}
        </ul>
      </div>

      {/* 冷静期确认 */}
      <Sheet
        open={coolingChoice !== null}
        onClose={() => setCoolingChoice(null)}
        title={t('responsible.cooling.confirmTitle')}
        footer={
          <div className="flex gap-3">
            <Button variant="secondary" className="flex-1" onClick={() => setCoolingChoice(null)}>
              {t('common.cancel')}
            </Button>
            <Button className="flex-1" disabled={busy} onClick={() => void confirmCooling()}>
              {t('responsible.cooling.confirm')}
            </Button>
          </div>
        }
      >
        <p className="text-[15px] leading-[21px] text-ink-2">
          {t('responsible.cooling.confirmText', {
            duration: coolingChoice ? t(`responsible.cooling.${coolingChoice}`) : '',
          })}
        </p>
        {actionError ? <p role="alert" className="mt-2 text-[14px] text-danger-text">{actionError}</p> : null}
      </Sheet>

      {/* 自我排除确认（输入 SELF-EXCLUSION） */}
      <Sheet
        open={exclusionChoice !== null}
        onClose={() => setExclusionChoice(null)}
        title={t('responsible.exclusion.confirmTitle')}
        footer={
          <div className="flex gap-3">
            <Button variant="secondary" className="flex-1" onClick={() => setExclusionChoice(null)}>
              {t('common.cancel')}
            </Button>
            <Button
              variant="danger"
              className="flex-1"
              disabled={busy || confirmText !== EXCLUSION_CONFIRM_PHRASE}
              onClick={() => void confirmExclusion()}
            >
              {t('responsible.exclusion.confirm')}
            </Button>
          </div>
        }
      >
        <p className="text-[15px] leading-[21px] text-ink-2">{t('responsible.exclusion.confirmText')}</p>
        <label htmlFor="rg-exclusion-confirm" className="mt-3 block text-[13px] text-ink-2">
          {t('responsible.exclusion.confirmLabel')}
        </label>
        <input
          id="rg-exclusion-confirm"
          value={confirmText}
          onChange={(event) => setConfirmText(event.target.value)}
          autoComplete="off"
          className="mt-1 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 font-num text-[16px] tracking-wide text-ink"
        />
        {actionError ? <p role="alert" className="mt-2 text-[14px] text-danger-text">{actionError}</p> : null}
      </Sheet>
    </section>
  )
}