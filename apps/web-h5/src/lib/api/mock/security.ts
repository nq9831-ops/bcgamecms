// 内存 2FA 状态：仅用于本地联调，固定演示 secret 并接受 123456。
import type { Enroll2faResult, TwoFaStatus } from '../types'
import { mockResolve } from './delay'

const DEMO_SECRET = 'JBSWY3DPEHPK3PXP'
const DEMO_OTPAUTH_URI = `otpauth://totp/bcgame:demo?secret=${DEMO_SECRET}&issuer=bcgame`

let enabled = false

export function get2faStatus(): Promise<TwoFaStatus> {
  return mockResolve({ enabled })
}

export function enroll2fa(): Promise<Enroll2faResult> {
  return mockResolve({ secret: DEMO_SECRET, otpauthUri: DEMO_OTPAUTH_URI })
}

export function activate2fa(code: string): Promise<TwoFaStatus> {
  if (code !== '123456') {
    return Promise.reject(new Error('auth.error.invalidCode'))
  }
  enabled = true
  return mockResolve({ enabled })
}

export function disable2fa(code: string): Promise<TwoFaStatus> {
  if (code !== '123456') {
    return Promise.reject(new Error('auth.error.invalidCode'))
  }
  enabled = false
  return mockResolve({ enabled })
}

export function resetSecurity(): void {
  enabled = false
}

export function seedTwoFaEnabled(value: boolean): void {
  enabled = value
}
