// 内存 KYC 文件与审核状态，供 MSW handler 复用。
import { serverNow } from '../../time/serverTime'
import type {
  KycDocumentKind,
  KycStatusResponse,
  KycSubmitInput,
} from '../types'
import { mockResolve } from './delay'

const uploadedFiles = new Map<KycDocumentKind, string>()
let fileSequence = 0
let status: KycStatusResponse = { status: 'verified' }

export function uploadDocument(kind: KycDocumentKind): Promise<{ fileId: string }> {
  fileSequence += 1
  const fileId = `KYC-FILE-${String(fileSequence).padStart(4, '0')}`
  uploadedFiles.set(kind, fileId)
  return mockResolve({ fileId })
}

export function submit(input: KycSubmitInput): Promise<KycStatusResponse> {
  if (
    uploadedFiles.get('front') !== input.frontFileId ||
    uploadedFiles.get('back') !== input.backFileId ||
    uploadedFiles.get('selfie') !== input.selfieFileId
  ) {
    return Promise.reject(new Error('kyc.error.fileRequired'))
  }

  const compactNumber = input.documentNumber.replace(/\s/g, '')
  status = {
    status: 'pending',
    level: input.level,
    documentType: input.documentType,
    documentNumberMasked: compactNumber.length > 4 ? `${'*'.repeat(compactNumber.length - 4)}${compactNumber.slice(-4)}` : '****',
    name: input.name,
    updatedAtMs: serverNow(),
  }
  return mockResolve({ ...status })
}

export function getStatus(): Promise<KycStatusResponse> {
  return mockResolve({ ...status })
}

export function resetKyc(): void {
  uploadedFiles.clear()
  fileSequence = 0
  status = { status: 'verified' }
}

export function seedKycStatus(nextStatus: KycStatusResponse): void {
  status = { ...nextStatus }
}
