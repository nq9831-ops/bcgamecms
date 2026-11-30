import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { ListGroup, ListRow } from '../../components/ListGroup'
import { Skeleton } from '../../components/Skeleton'
import { Switch } from '../../components/Switch'
import { api } from '../../lib/api'
import type { Enroll2faResult } from '../../lib/api'
import { ApiError } from '../../lib/api/http/errors'
import { t } from '../../lib/i18n'

export default function SecurityPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const statusQuery = useQuery({ queryKey: ['auth', '2fa'], queryFn: api.auth.get2faStatus })
  const [enrollment, setEnrollment] = useState<Enroll2faResult | null>(null)
  const [showDisable, setShowDisable] = useState(false)
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  const enabled = statusQuery.data?.enabled ?? false

  const updateStatus = (next: { enabled: boolean }) => {
    queryClient.setQueryData(['auth', '2fa'], next)
  }

  const enroll = async () => {
    setPending(true)
    setError(null)
    try {
      setEnrollment(await api.auth.enroll2fa())
    } catch {
      setError(t('security.error'))
    } finally {
      setPending(false)
    }
  }

  const submitCode = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!/^\d{6}$/.test(code)) {
      setError(t('auth.error.otpLength'))
      return
    }
    setPending(true)
    setError(null)
    try {
      if (enabled) {
        updateStatus(await api.auth.disable2fa(code))
        setShowDisable(false)
      } else {
        updateStatus(await api.auth.activate2fa(code))
        setEnrollment(null)
      }
      setCode('')
    } catch (cause) {
      const invalidCode = (ApiError.is(cause) && cause.code === 'INVALID_CODE') ||
        (cause instanceof Error && cause.message === 'auth.error.invalidCode')
      setError(t(invalidCode ? 'auth.error.invalidCode' : 'security.error'))
    } finally {
      setPending(false)
    }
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
            onChange={(checked) => {
              if (checked) void enroll()
              else setShowDisable(true)
            }}
          />
        </div>
        <p className="mt-3 text-[15px] font-medium text-ink" aria-live="polite">
          {t(enabled ? 'security.enabled' : 'security.disabled')}
        </p>
      </div>

      {!enabled && !enrollment ? (
        <Button className="w-full" onClick={() => void enroll()} disabled={pending}>
          {t('security.enroll')}
        </Button>
      ) : null}

      {!enabled && enrollment ? (
        <div className="space-y-3 rounded-card bg-surface p-4">
          <p className="text-[14px] leading-[20px] text-ink-2">{t('security.enrollHint')}</p>
          <div>
            <p className="text-[13px] text-ink-3">{t('security.secret')}</p>
            <code className="mt-1 block break-all rounded-control bg-surface-2 px-3 py-2 font-num text-[16px] text-ink">
              {enrollment.secret}
            </code>
          </div>
          <a
            href={enrollment.otpauthUri}
            className="inline-flex min-h-11 items-center font-medium text-accent-text"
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
          {error ? <p role="alert" className="text-[14px] text-danger-text">{error}</p> : null}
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
      {error && !enrollment && !showDisable ? <p role="alert" className="text-[14px] text-danger-text">{error}</p> : null}

      <ListGroup>
        <ListRow
          title={t('security.responsible')}
          chevron
          onClick={() => navigate('/responsible')}
        />
      </ListGroup>
    </section>
  )
}
