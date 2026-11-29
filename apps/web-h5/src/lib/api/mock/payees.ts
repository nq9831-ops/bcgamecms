// 内存收款账户；响应只保留掩码账号，绝不回显完整账号。
import { serverNow } from '../../time/serverTime'
import type { CreatePayeeInput, Payee, PayeeVerification } from '../types'
import { mockResolve } from './delay'

const payees = new Map<string, Payee>()
const verifications = new Map<string, PayeeVerification>()
let sequence = 0

function maskAccount(accountNo: string): string {
  const compact = accountNo.replace(/\s/g, '')
  return compact.length > 4 ? `**** ${compact.slice(-4)}` : '****'
}

export function listPayees(): Promise<Payee[]> {
  return mockResolve(Array.from(payees.values(), (payee) => ({ ...payee })))
}

export function createPayee(input: CreatePayeeInput): Promise<Payee> {
  sequence += 1
  const payee: Payee = {
    id: `PAYEE-20261128-${String(sequence).padStart(4, '0')}`,
    name: input.name,
    accountMasked: maskAccount(input.accountNo),
    method: input.method,
    verified: false,
    verificationStatus: 0,
    createdAtMs: serverNow(),
  }
  payees.set(payee.id, payee)
  return mockResolve({ ...payee })
}

export function deletePayee(id: string): Promise<void> {
  payees.delete(id)
  verifications.delete(id)
  return mockResolve(undefined)
}

export function submitPayeeVerification(id: string): Promise<{ verificationId: string }> {
  sequence += 1
  const verificationId = `PAYEE-VERIFY-${sequence}`
  verifications.set(id, { id: verificationId, payeeId: id, status: 1, submittedAtMs: serverNow() })
  const payee = payees.get(id)
  if (payee) payees.set(id, { ...payee, verificationStatus: 1 })
  return mockResolve({ verificationId })
}

export function getPayeeVerification(id: string): Promise<PayeeVerification> {
  return mockResolve(verifications.get(id) ?? { payeeId: id, status: 0 })
}

export function resetPayees(): void {
  payees.clear()
  verifications.clear()
  sequence = 0
}
