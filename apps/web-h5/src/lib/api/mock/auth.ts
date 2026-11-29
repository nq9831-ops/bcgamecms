// 「示例数据」认证：登录 / 注册 / 2FA 验证占位（09 §2.1）。
// 仅用于 msw 本地联调：任意非空账号密码即成功；真实校验在 auth 服务。
import type { AuthResult, AuthSession, LoginInput, RegisterInput, Verify2faInput } from '../contract'
import { PROFILE_SEED } from './profile'
import { mockResolve } from './delay'
import { clearSession } from '../http/token'
import * as securityMock from './security'

const TOKEN_TTL_SEC = 900

function issueSession(login: string): AuthSession {
  return {
    accessToken: `mock-access-${encodeURIComponent(login)}`,
    expiresInSec: TOKEN_TTL_SEC,
    requires2fa: false,
    user: {
      id: PROFILE_SEED.userId,
      nickname: PROFILE_SEED.nickname,
      level: PROFILE_SEED.level,
      kycStatus: PROFILE_SEED.kycStatus,
    },
  }
}

export async function login(input: LoginInput): Promise<AuthResult> {
  if (input.login.trim() === '' || input.password.trim() === '') {
    return { ok: false, message: 'auth.error.invalidCredentials' }
  }
  const { enabled } = await securityMock.get2faStatus()
  if (enabled) {
    if (input.otpCode === undefined) return { ok: true, requires2fa: true }
    if (input.otpCode !== '123456') return { ok: false, message: 'auth.error.invalidCode' }
  }
  return { ok: true, session: issueSession(input.login) }
}

export function register(input: RegisterInput): Promise<AuthResult> {
  if (input.login.trim() === '' || input.password.trim() === '') {
    return mockResolve({ ok: false, message: 'auth.error.invalidCredentials' })
  }
  return login(input)
}

export function verify2fa(input: Verify2faInput): Promise<AuthResult> {
  if (input.code.trim().length !== 6) {
    return mockResolve({ ok: false, message: 'auth.error.invalidCode' })
  }
  return mockResolve({ ok: true, session: { ...issueSession(input.challengeId), requires2fa: false } })
}

export function logout(): Promise<void> {
  clearSession()
  return mockResolve(undefined)
}

export function resetAuth(): void {
  securityMock.resetSecurity()
}
