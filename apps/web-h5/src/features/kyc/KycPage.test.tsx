import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import * as kycMock from '../../lib/api/mock/kyc'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import KycPage from './KycPage'

const documents = [
  ['front', t('kyc.document.front')],
  ['back', t('kyc.document.back')],
  ['selfie', t('kyc.document.selfie')],
] as const

beforeEach(() => kycMock.resetKyc())
afterEach(() => {
  cleanup()
  kycMock.resetKyc()
  vi.restoreAllMocks()
})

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

  it('uploads all three documents and submits the KYC form', async () => {
    renderWithProviders(<KycPage />, { route: '/kyc' })

    fireEvent.change(await screen.findByLabelText(t('kyc.level')), { target: { value: '2' } })
    fireEvent.change(screen.getByLabelText(t('kyc.documentType')), { target: { value: 'passport' } })
    fireEvent.change(screen.getByLabelText(t('kyc.documentNumber')), { target: { value: 'E12345678' } })
    fireEvent.change(screen.getByLabelText(t('kyc.name')), { target: { value: 'Alice' } })
    for (const [kind, label] of documents) {
      fireEvent.change(screen.getByLabelText(label), {
        target: { files: [new File([kind], `${kind}.webp`, { type: 'image/webp' })] },
      })
    }
    fireEvent.click(screen.getByRole('button', { name: t('kyc.submit') }))

    expect(await screen.findByText(t('kyc.status.pending'))).toBeInTheDocument()
    await waitFor(() => expect(kycMock.getStatus()).resolves.toMatchObject({
      status: 'pending',
      documentType: 'passport',
      documentNumberMasked: '*****5678',
    }))
  })

  it('shows the rejection reason and allows resubmission', async () => {
    kycMock.seedKycStatus({ status: 'rejected', rejectionReason: 'document.unreadable' })
    renderWithProviders(<KycPage />, { route: '/kyc' })

    expect(await screen.findByText('document.unreadable')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: t('kyc.submit') })).toBeInTheDocument()
  })
})
