import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type ChangeEvent, type FormEvent } from 'react'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Skeleton } from '../../components/Skeleton'
import { api } from '../../lib/api'
import type { KycDocumentKind, KycDocumentType, KycStatusResponse } from '../../lib/api'
import { t } from '../../lib/i18n'

const MAX_FILE_BYTES = 5 * 1024 * 1024
const ACCEPTED_TYPES = new Set(['image/jpeg', 'image/jpg', 'image/png', 'image/webp'])
const DOCUMENT_KINDS: readonly KycDocumentKind[] = ['front', 'back', 'selfie']
const EMPTY_FILES: Record<KycDocumentKind, File | null> = { front: null, back: null, selfie: null }

function StatusCard({ status }: { status: KycStatusResponse }) {
  return (
    <section className="rounded-card bg-surface p-4" aria-live="polite">
      <h2 className="text-[20px] font-semibold text-ink">{t(`kyc.status.${status.status}`)}</h2>
      <p className="mt-2 text-[15px] leading-[21px] text-ink-2">
        {t(status.status === 'pending'
          ? 'kyc.pendingHint'
          : status.status === 'verified'
            ? 'kyc.verifiedHint'
            : status.status === 'rejected'
              ? 'kyc.rejectedHint'
              : 'kyc.noneHint')}
      </p>
      {status.rejectionReason ? (
        <div className="mt-3 rounded-control bg-danger/10 px-3 py-2.5">
          <p className="text-[13px] font-medium text-danger">{t('kyc.rejectionReason')}</p>
          <p className="mt-1 break-words text-[14px] text-danger">{t(status.rejectionReason)}</p>
        </div>
      ) : null}
      {status.documentNumberMasked ? (
        <p className="mt-3 font-num text-[13px] text-ink-3">
          {t('kyc.documentNumber')}: {status.documentNumberMasked}
        </p>
      ) : null}
    </section>
  )
}

export default function KycPage() {
  const queryClient = useQueryClient()
  const statusQuery = useQuery({ queryKey: ['kyc', 'status'], queryFn: api.kyc.getStatus })
  const [level, setLevel] = useState('2')
  const [documentType, setDocumentType] = useState<KycDocumentType>('id_card')
  const [documentNumber, setDocumentNumber] = useState('')
  const [name, setName] = useState('')
  const [files, setFiles] = useState(EMPTY_FILES)
  const [fileErrors, setFileErrors] = useState<Partial<Record<KycDocumentKind, string>>>({})
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)

  const selectFile = (kind: KycDocumentKind, event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0] ?? null
    setFiles((previous) => ({ ...previous, [kind]: file }))
    setFileErrors((previous) => {
      const next = { ...previous }
      delete next[kind]
      return next
    })
    if (!file) return
    if (!ACCEPTED_TYPES.has(file.type)) {
      setFileErrors((previous) => ({ ...previous, [kind]: t('kyc.error.fileType') }))
      setFiles((previous) => ({ ...previous, [kind]: null }))
    } else if (file.size > MAX_FILE_BYTES) {
      setFileErrors((previous) => ({ ...previous, [kind]: t('kyc.error.fileSize') }))
      setFiles((previous) => ({ ...previous, [kind]: null }))
    }
  }

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!documentNumber.trim() || !name.trim()) {
      setError(t('kyc.error.required'))
      return
    }
    if (DOCUMENT_KINDS.some((kind) => !files[kind] || fileErrors[kind])) {
      setError(t('kyc.error.fileRequired'))
      return
    }

    setPending(true)
    setError(null)
    try {
      const fileIds = {} as Record<KycDocumentKind, string>
      for (const kind of DOCUMENT_KINDS) {
        const file = files[kind]
        if (!file) continue
        const uploaded = await api.kyc.uploadDocument({ kind, file })
        fileIds[kind] = uploaded.fileId
      }
      await api.kyc.submit({
        level: Number(level),
        documentType,
        documentNumber: documentNumber.trim(),
        name: name.trim(),
        frontFileId: fileIds.front,
        backFileId: fileIds.back,
        selfieFileId: fileIds.selfie,
      })
      await queryClient.invalidateQueries({ queryKey: ['kyc', 'status'] })
    } catch {
      setError(t('kyc.error.submitFailed'))
    } finally {
      setPending(false)
    }
  }

  if (statusQuery.isPending) {
    return <div aria-busy="true"><Skeleton lines={4} /></div>
  }
  if (statusQuery.isError) {
    return (
      <Empty
        variant="error"
        title={t('kyc.error.loadFailed')}
        actionLabel={t('common.retry')}
        onAction={() => void statusQuery.refetch()}
      />
    )
  }

  const status = statusQuery.data
  const showForm = status?.status === 'none' || status?.status === 'rejected'

  return (
    <section className="space-y-4">
      <h1 className="text-[28px] font-bold leading-[34px] text-ink">{t('page.kyc')}</h1>
      {status ? <StatusCard status={status} /> : null}

      {showForm ? (
        <form noValidate onSubmit={handleSubmit} className="space-y-4 rounded-card bg-surface p-4">
          <div>
            <label htmlFor="kyc-level" className="text-[15px] font-medium text-ink">{t('kyc.level')}</label>
            <select
              id="kyc-level"
              value={level}
              onChange={(event) => setLevel(event.target.value)}
              className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
            >
              <option value="1">1</option>
              <option value="2">2</option>
              <option value="3">3</option>
            </select>
          </div>
          <div>
            <label htmlFor="kyc-document-type" className="text-[15px] font-medium text-ink">{t('kyc.documentType')}</label>
            <select
              id="kyc-document-type"
              value={documentType}
              onChange={(event) => setDocumentType(event.target.value as KycDocumentType)}
              className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
            >
              {(['id_card', 'passport', 'driver_license'] as const).map((type) => (
                <option key={type} value={type}>{t(`kyc.docType.${type}`)}</option>
              ))}
            </select>
          </div>
          <div>
            <label htmlFor="kyc-document-number" className="text-[15px] font-medium text-ink">{t('kyc.documentNumber')}</label>
            <input
              id="kyc-document-number"
              value={documentNumber}
              onChange={(event) => setDocumentNumber(event.target.value)}
              className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
            />
          </div>
          <div>
            <label htmlFor="kyc-name" className="text-[15px] font-medium text-ink">{t('kyc.name')}</label>
            <input
              id="kyc-name"
              value={name}
              onChange={(event) => setName(event.target.value)}
              className="mt-1.5 h-11 w-full rounded-control border border-separator bg-surface-2 px-3 text-[17px] text-ink"
            />
          </div>

          <fieldset>
            <legend className="text-[15px] font-medium text-ink">{t('kyc.document.selfie')}</legend>
            <p className="mt-1 text-[13px] text-ink-3">{t('kyc.uploadHint')}</p>
            <div className="mt-2 space-y-3">
              {DOCUMENT_KINDS.map((kind) => (
                <div key={kind}>
                  <label htmlFor={`kyc-${kind}`} className="text-[14px] text-ink-2">{t(`kyc.document.${kind}`)}</label>
                  <input
                    id={`kyc-${kind}`}
                    type="file"
                    accept="image/jpeg,image/png,image/webp"
                    onChange={(event) => selectFile(kind, event)}
                    aria-invalid={Boolean(fileErrors[kind])}
                    aria-describedby={fileErrors[kind] ? `kyc-${kind}-error` : undefined}
                    className="mt-1 block w-full text-[14px] text-ink-2"
                  />
                  {files[kind] ? <p className="mt-1 text-[13px] text-ink-3">{files[kind]?.name}</p> : null}
                  {fileErrors[kind] ? (
                    <p id={`kyc-${kind}-error`} className="mt-1 text-[13px] text-danger">{fileErrors[kind]}</p>
                  ) : null}
                </div>
              ))}
            </div>
          </fieldset>

          {error ? <p role="alert" className="text-[14px] text-danger">{error}</p> : null}
          <Button type="submit" className="w-full" disabled={pending}>
            {t(pending ? 'kyc.submitting' : 'kyc.submit')}
          </Button>
        </form>
      ) : null}
    </section>
  )
}
