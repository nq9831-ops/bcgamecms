// 内存收款账户；响应只保留掩码账号，绝不回显完整账号。
import { serverNow } from '../../time/serverTime'
import type { CreatePayeeInput, Payee } from '../types'
import { mockResolve } from './delay'

const payees = new Map<string, Payee>()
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
    createdAtMs: serverNow(),
  }
  payees.set(payee.id, payee)
  return mockResolve({ ...payee })
}

export function deletePayee(id: string): Promise<void> {
  payees.delete(id)
  return mockResolve(undefined)
}

export function resetPayees(): void {
  payees.clear()
  sequence = 0
  // 提现演示需要一个已验证账户；新建账户仍一律待验证。
  payees.set('PAYEE-SEED-001', {
    id: 'PAYEE-SEED-001',
    name: 'Demo Bank Account',
    accountMasked: '**** 8842',
    method: 'bank',
    verified: true,
    createdAtMs: serverNow(),
  })
}
