import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import type { PayeeMethod } from '../../lib/api'
import { t } from '../../lib/i18n'

const PAYEE_METHODS: readonly PayeeMethod[] = ['bank', 'alipay', 'wechat', 'usdt']

function PayeeVerificationAction({ payeeId, verified }: { payeeId: string; verified: boolean }) {
  const queryClient = useQueryClient()
  const verification = useQuery({
    queryKey: ['wallet', 'payee-verification', payeeId],
    queryFn: () => api.wallet.getPayeeVerification(payeeId),
    enabled: !verified,
  })
  const submit = useMutation({
    mutationFn: () => api.wallet.submitPayeeVerification(payeeId),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['wallet', 'payee-verification', payeeId] }),
        queryClient.invalidateQueries({ queryKey: ['wallet', 'payees'] }),
      ])
    },
  })
  if (verified) return <p className="mt-2 text-[13px] text-success-text">{t('payees.verificationApproved')}</p>
  const status = verification.data?.status ?? 0
  return (
    <div className="mt-2 space-y-2">
      {status === 1 ? <p className="text-[13px] text-warning-text">{t('payees.verificationPending')}</p> : null}
      {status === 3 ? <p className="text-[13px] text-danger-text">{t('payees.verificationRejected')}</p> : null}
      {status !== 1 ? (
        <Button variant="secondary" disabled={submit.isPending} onClick={() => submit.mutate()}>
          {t(submit.isPending ? 'payees.verificationSubmitting' : 'payees.verificationSubmit')}
        </Button>
      ) : null}
    </div>
  )
}

export default function PayeesPage() {
  const queryClient = useQueryClient()
  const payeesQuery = useQuery({ queryKey: ['wallet', 'payees'], queryFn: api.wallet.listPayees })
  const [name, setName] = useState('')
  const [accountNo, setAccountNo] = useState('')
  const [method, setMethod] = useState<PayeeMethod>('bank')
  const [payeeToDelete, setPayeeToDelete] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  const createPayee = useMutation({
    mutationFn: (input: Parameters<typeof api.wallet.createPayee>[0]) => api.wallet.createPayee(input),
    onSuccess: async () => {
      setName('')
      setAccountNo('')
      setError(null)
      await queryClient.invalidateQueries({ queryKey: ['wallet', 'payees'] })
    },
    onError: () => setError(t('payees.error.createFailed')),
  })
  const deletePayee = useMutation({
    mutationFn: (id: string) => api.wallet.deletePayee(id),
    onSuccess: async () => {
      setPayeeToDelete(null)
      setError(null)
      await queryClient.invalidateQueries({ queryKey: ['wallet', 'payees'] })
    },
    onError: () => setError(t('payees.error.deleteFailed')),
  })

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!name.trim() || !accountNo.trim()) {
      setError(t('payees.error.required'))
      return
    }
    setError(null)
    createPayee.mutate({ name: name.trim(), accountNo: accountNo.trim(), method })
  }

  return (
    <section className="space-y-4">
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.payees')}</h1>
      <p className="text-[14px] leading-[20px] text-ink-2">{t('payees.description')}</p>

      {payeesQuery.isPending ? <Skeleton lines={3} /> : null}
      {payeesQuery.isError ? (
        <Empty
          variant="error"
          title={t('payees.error.loadFailed')}
          actionLabel={t('common.retry')}
          onAction={() => void payeesQuery.refetch()}
        />
      ) : null}
      {payeesQuery.data?.length === 0 ? <Empty title={t('payees.empty')} /> : null}
      {payeesQuery.data && payeesQuery.data.length > 0 ? (
        <ul className="space-y-2">
          {payeesQuery.data.map((payee) => (
            <li key={payee.id} className="rounded-card bg-surface p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                  <h2 className="truncate text-[17px] font-semibold text-ink">{payee.name}</h2>
                  <p className="mt-1 font-num text-[15px] text-ink-2">{payee.accountMasked}</p>
                  <p className="mt-1 text-[13px] text-ink-3">
                    {t(`payees.method.${payee.method}`)} · {t(payee.verified ? 'payees.verified' : 'payees.unverified')}
                  </p>
                  <PayeeVerificationAction payeeId={payee.id} verified={payee.verified} />
                </div>
                <Button
                  variant="ghost"
                  aria-label={t('payees.delete')}
                  disabled={deletePayee.isPending}
                  onClick={() => {
                    setError(null)
                    setPayeeToDelete(payee.id)
                  }}
                >
                  {t(deletePayee.isPending && deletePayee.variables === payee.id ? 'payees.deleting' : 'payees.delete')}
                </Button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}

      {payeeToDelete ? (
        <div role="alertdialog" aria-label={t('payees.delete')} className="space-y-3 rounded-card bg-surface p-4">
          <p className="text-[15px] text-ink">
            {t('payees.deleteConfirm', { name: payeesQuery.data?.find((payee) => payee.id === payeeToDelete)?.name ?? '' })}
          </p>
          <div className="flex gap-2">
            <Button variant="secondary" className="flex-1" onClick={() => setPayeeToDelete(null)} disabled={deletePayee.isPending}>
              {t('common.cancel')}
            </Button>
            <Button
              variant="danger"
              className="flex-1"
              disabled={deletePayee.isPending}
              onClick={() => {
                setError(null)
                deletePayee.mutate(payeeToDelete)
              }}
            >
              {t(deletePayee.isPending ? 'payees.deleting' : 'common.confirm')}
            </Button>
          </div>
        </div>
      ) : null}

      <form noValidate onSubmit={handleSubmit} className="space-y-3 rounded-card bg-surface p-4">
        <h2 className="text-[17px] font-semibold text-ink">{t('payees.create')}</h2>
        <div>
          <label htmlFor="payee-name" className="text-[14px] text-ink-2">{t('payees.name')}</label>
          <input
            id="payee-name"
            value={name}
            onChange={(event) => setName(event.target.value)}
            className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
          />
        </div>
        <div>
          <label htmlFor="payee-account" className="text-[14px] text-ink-2">{t('payees.accountNo')}</label>
          <input
            id="payee-account"
            inputMode="numeric"
            autoComplete="off"
            value={accountNo}
            onChange={(event) => setAccountNo(event.target.value)}
            className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 font-num text-[17px] text-ink"
          />
        </div>
        <div>
          <label htmlFor="payee-method" className="text-[14px] text-ink-2">{t('payees.method')}</label>
          <select
            id="payee-method"
            value={method}
            onChange={(event) => setMethod(event.target.value as PayeeMethod)}
            className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
          >
            {PAYEE_METHODS.map((item) => (
              <option key={item} value={item}>{t(`payees.method.${item}`)}</option>
            ))}
          </select>
        </div>
        {error ? <p role="alert" className="text-[14px] text-danger-text">{error}</p> : null}
        <Button type="submit" className="w-full" disabled={createPayee.isPending}>
          {t(createPayee.isPending ? 'payees.creating' : 'payees.create')}
        </Button>
      </form>
    </section>
  )
}
