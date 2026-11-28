import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { Switch } from '../../components/Switch'
import { api } from '../../lib/api'
import type { Enroll2faResult } from '../../lib/api'
import { ApiError } from '../../lib/api/http/errors'
import { t } from '../../lib/i18n'

export default function SecurityPage() {
  const queryClient = useQueryClient()
  const statusQuery = useQuery({ queryKey: ['auth', '2fa'], queryFn: api.auth.get2faStatus })
  const [enrollment, setEnrollment] = useState<Enroll2faResult | null>(null)
  const [showDisable, setShowDisable] = useState(false)
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const enabled = statusQuery.data?.enabled ?? false

  const updateStatus = async (next: { enabled: boolean }) => {
    queryClient.setQueryData(['auth', '2fa'], next)
    await queryClient.invalidateQueries({ queryKey: ['auth', '2fa'] })
  }

  const handleMutationError = (cause: unknown) => {
    const invalidCode = (ApiError.is(cause) && cause.code === 'INVALID_CODE') ||
      (cause instanceof Error && cause.message === 'auth.error.invalidCode')
    setError(t(invalidCode ? 'auth.error.invalidCode' : 'security.error'))
  }

  const enroll = useMutation({
    mutationFn: api.auth.enroll2fa,
    onSuccess: (next) => {
      setError(null)
      setEnrollment(next)
    },
    onError: () => setError(t('security.error')),
  })
  const activate = useMutation({
    mutationFn: api.auth.activate2fa,
    onSuccess: async (next) => {
      setError(null)
      setEnrollment(null)
      setShowDisable(false)
      setCode('')
      await updateStatus(next)
    },
    onError: handleMutationError,
  })
  const disable = useMutation({
    mutationFn: api.auth.disable2fa,
    onSuccess: async (next) => {
      setError(null)
      setShowDisable(false)
      setCode('')
      await updateStatus(next)
    },
    onError: handleMutationError,
  })
  const pending = enroll.isPending || activate.isPending || disable.isPending

  const startEnrollment = () => {
    setError(null)
    enroll.mutate()
  }

  const submitCode = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!/^\d{6}$/.test(code)) {
      setError(t('auth.error.otpLength'))
      return
    }
    setError(null)
    if (enabled) disable.mutate(code)
    else activate.mutate(code)
  }

  if (statusQuery.isPending) {
    return <div aria-busy="true"><Skeleton lines={3} /></div>
  }
  if (statusQuery.isError) {
    return (
      <Empty
        variant="error"
        title={t('security.error')}
        actionLabel={t('common.retry')}
        onAction={() => void statusQuery.refetch()}
      />
    )
  }

  return (
    <section className="space-y-4">
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.security')}</h1>
      <div className="rounded-card bg-surface p-4">
        <div className="flex items-center justify-between gap-3">
          <div>
            <h2 className="text-[17px] font-semibold text-ink">{t('security.title')}</h2>
            <p className="mt-1 text-[13px] leading-[18px] text-ink-2">{t('security.description')}</p>
          </div>
          <Switch
            checked={enabled}
            label={t('security.toggle')}
            disabled={pending}
            onChange={(checked) => {
              if (checked) startEnrollment()
              else setShowDisable(true)
            }}
          />
        </div>
        <p className="mt-3 text-[15px] font-medium text-ink" aria-live="polite">
          {t(enabled ? 'security.enabled' : 'security.disabled')}
        </p>
      </div>

      {!enabled && !enrollment ? (
        <Button className="w-full" onClick={startEnrollment} disabled={pending}>
          {t('security.enroll')}
        </Button>
      ) : null}

      {!enabled && enrollment ? (
        <div className="space-y-3 rounded-card bg-surface p-4">
          <p className="text-[14px] leading-[20px] text-ink-2">{t('security.enrollHint')}</p>
          <div>
            <label htmlFor="security-secret" className="text-[13px] text-ink-3">{t('security.secret')}</label>
            <input
              id="security-secret"
              readOnly
              value={enrollment.secret}
              onFocus={(event) => event.currentTarget.select()}
              className="mt-1 block h-11 w-full rounded-control bg-surface-2 px-3 font-num text-[16px] text-ink"
            />
          </div>
          <a
            href={enrollment.otpauthUri}
            className="inline-flex min-h-11 items-center font-medium text-accent"
          >
            {t('security.otpauth')}
          </a>
        </div>
      ) : null}

      {enrollment || (enabled && showDisable) ? (
        <form noValidate onSubmit={submitCode} className="space-y-3 rounded-card bg-surface p-4">
          <label htmlFor="security-code" className="block text-[15px] font-medium text-ink">
            {t('security.code')}
          </label>
          <p className="text-[13px] text-ink-2">{t(enabled ? 'security.disableHint' : 'security.codeHint')}</p>
          <input
            id="security-code"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            value={code}
            onChange={(event) => setCode(event.target.value.replace(/\D/g, ''))}
            className="h-11 w-full rounded-control border border-separator bg-surface-2 px-3 font-num text-[17px] tracking-[0.3em] text-ink"
          />
          {error ? <p role="alert" className="text-[14px] text-danger">{error}</p> : null}
          <Button type="submit" className="w-full" disabled={pending}>
            {t(enabled ? 'security.disable' : 'security.activate')}
          </Button>
        </form>
      ) : null}

      {enabled && !showDisable ? (
        <Button variant="danger" className="w-full" onClick={() => setShowDisable(true)}>
          {t('security.disable')}
        </Button>
      ) : null}
      {error && !enrollment && !showDisable ? <p role="alert" className="text-[14px] text-danger">{error}</p> : null}
    </section>
  )
}
