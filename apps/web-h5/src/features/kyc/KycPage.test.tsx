import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import * as kycMock from '../../lib/api/mock/kyc'
import { changeLocale, t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import KycPage from './KycPage'

const documents = [
  ['front', t('kyc.document.front')],
  ['back', t('kyc.document.back')],
  ['selfie', t('kyc.document.selfie')],
] as const

beforeEach(() => {
  kycMock.resetKyc()
  kycMock.seedKycStatus({ status: 'none' })
})
afterEach(() => {
  cleanup()
  kycMock.resetKyc()
  vi.restoreAllMocks()
})

function fillKycForm(
  files = {
    front: new File(['front'], 'front.png', { type: 'image/png' }),
    back: new File(['back'], 'back.jpg', { type: 'image/jpeg' }),
    selfie: new File(['selfie'], 'selfie.webp', { type: 'image/webp' }),
  },
  { level = '2', documentNumber = 'E12345678', name = 'Alice' } = {},
) {
  fireEvent.change(screen.getByLabelText(t('kyc.level')), { target: { value: level } })
  fireEvent.change(screen.getByLabelText(t('kyc.documentType')), { target: { value: 'passport' } })
  fireEvent.change(screen.getByLabelText(t('kyc.documentNumber')), { target: { value: documentNumber } })
  fireEvent.change(screen.getByLabelText(t('kyc.name')), { target: { value: name } })
  for (const [kind, label] of documents) {
    fireEvent.change(screen.getByLabelText(label), { target: { files: [files[kind]] } })
  }
}

describe('KycPage', () => {
  it('rejects unsupported files and files larger than 5 MB before upload', async () => {
    const upload = vi.spyOn(api.kyc, 'uploadDocument')
    renderWithProviders(<KycPage />, { route: '/kyc' })
    const front = await screen.findByLabelText(t('kyc.document.front'))

    fireEvent.change(front, {
      target: { files: [new File(['pdf'], 'front.pdf', { type: 'application/pdf' })] },
    })
    expect(screen.getByText(t('kyc.error.fileType'))).toBeInTheDocument()

    fireEvent.change(front, {
      target: { files: [new File([new Uint8Array(5 * 1024 * 1024 + 1)], 'front.png', { type: 'image/png' })] },
    })
    expect(screen.getByText(t('kyc.error.fileSize'))).toBeInTheDocument()
    expect(upload).not.toHaveBeenCalled()
  })

  it('shows a not-verified hint without the rejected hint in the none state in both locales', async () => {
    try {
      for (const locale of ['zh-CN', 'en-US'] as const) {
        await changeLocale(locale)
        renderWithProviders(<KycPage />, { route: '/kyc' })

        expect(await screen.findByText(t('kyc.status.none'))).toBeInTheDocument()
        expect(screen.getByText(t('kyc.noneHint'))).toBeInTheDocument()
        expect(screen.queryByText(t('kyc.rejectedHint'))).not.toBeInTheDocument()
        cleanup()
      }
    } finally {
      await changeLocale('zh-CN')
    }
  })

  it('accepts a document at exactly 5 MB and submits successfully', async () => {
    const submit = vi.spyOn(api.kyc, 'submit')
    renderWithProviders(<KycPage />, { route: '/kyc' })
    await screen.findByLabelText(t('kyc.document.front'))
    const files = {
      front: new File([new Uint8Array(5 * 1024 * 1024)], 'front.png', { type: 'image/png' }),
      back: new File(['back'], 'back.jpg', { type: 'image/jpeg' }),
      selfie: new File(['selfie'], 'selfie.webp', { type: 'image/webp' }),
    }
    fillKycForm(files)
    expect(screen.queryByText(t('kyc.error.fileSize'))).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('kyc.submit') }))

    await waitFor(() => expect(screen.getByText(t('kyc.status.pending'))).toBeInTheDocument(), { timeout: 3000 })
    expect(submit).toHaveBeenCalledTimes(1)
  })

  it('uploads front, back and selfie sequentially with exact files and submits their exact IDs', async () => {
    const uploadDocument = api.kyc.uploadDocument
    let releaseFront!: () => void
    const upload = vi.spyOn(api.kyc, 'uploadDocument')
      .mockImplementationOnce((input) => new Promise<void>((resolve) => { releaseFront = resolve })
        .then(() => uploadDocument(input)))
    const submit = vi.spyOn(api.kyc, 'submit')
    renderWithProviders(<KycPage />, { route: '/kyc' })
    await screen.findByLabelText(t('kyc.document.front'))
    const files = {
      front: new File(['front image'], 'front.png', { type: 'image/png' }),
      back: new File(['back image'], 'back.jpg', { type: 'image/jpeg' }),
      selfie: new File(['selfie image'], 'selfie.webp', { type: 'image/webp' }),
    }
    fillKycForm(files, { level: '3', documentNumber: ' E12345678 ', name: ' Alice ' })
    fireEvent.click(screen.getByRole('button', { name: t('kyc.submit') }))

    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
    expect(upload).toHaveBeenNthCalledWith(1, { kind: 'front', file: files.front })
    expect(submit).not.toHaveBeenCalled()

    releaseFront()
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(2))
    expect(upload).toHaveBeenNthCalledWith(2, { kind: 'back', file: files.back })
    expect(submit).not.toHaveBeenCalled()

    await waitFor(() => expect(upload).toHaveBeenCalledTimes(3))
    expect(upload).toHaveBeenNthCalledWith(3, { kind: 'selfie', file: files.selfie })
    await waitFor(() => expect(submit).toHaveBeenCalledWith({
      level: 3,
      documentType: 'passport',
      documentNumber: 'E12345678',
      name: 'Alice',
      frontFileId: 'KYC-FILE-0001',
      backFileId: 'KYC-FILE-0002',
      selfieFileId: 'KYC-FILE-0003',
    }))
    await waitFor(() => expect(screen.getByText(t('kyc.status.pending'))).toBeInTheDocument(), { timeout: 3000 })
    await waitFor(() => expect(kycMock.getStatus()).resolves.toMatchObject({
      status: 'pending',
      documentType: 'passport',
      documentNumberMasked: '*****5678',
    }))
  })

  it('refetches status after submit instead of trusting the submit response', async () => {
    const getStatus = vi.spyOn(api.kyc, 'getStatus')
      .mockResolvedValueOnce({ status: 'none' })
      .mockResolvedValueOnce({ status: 'pending', updatedAtMs: 123 })
    vi.spyOn(api.kyc, 'submit').mockResolvedValue({ status: 'verified' })
    renderWithProviders(<KycPage />, { route: '/kyc' })
    await screen.findByLabelText(t('kyc.document.front'))
    fillKycForm()
    fireEvent.click(screen.getByRole('button', { name: t('kyc.submit') }))

    await waitFor(() => expect(screen.getByText(t('kyc.status.pending'))).toBeInTheDocument(), { timeout: 3000 })
    expect(screen.queryByText(t('kyc.status.verified'))).not.toBeInTheDocument()
    expect(getStatus).toHaveBeenCalledTimes(2)
  })

  it('shows the rejection reason and allows resubmission', async () => {
    const submit = vi.spyOn(api.kyc, 'submit')
    kycMock.seedKycStatus({ status: 'rejected', rejectionReason: 'document.unreadable' })
    renderWithProviders(<KycPage />, { route: '/kyc' })

    expect(await screen.findByText('document.unreadable')).toBeInTheDocument()
    fillKycForm()
    fireEvent.click(screen.getByRole('button', { name: t('kyc.submit') }))

    await waitFor(() => expect(screen.getByText(t('kyc.status.pending'))).toBeInTheDocument(), { timeout: 3000 })
    expect(screen.queryByText('document.unreadable')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: t('kyc.submit') })).not.toBeInTheDocument()
    expect(submit).toHaveBeenCalledWith({
      level: 2,
      documentType: 'passport',
      documentNumber: 'E12345678',
      name: 'Alice',
      frontFileId: 'KYC-FILE-0001',
      backFileId: 'KYC-FILE-0002',
      selfieFileId: 'KYC-FILE-0003',
    })
  })
})
