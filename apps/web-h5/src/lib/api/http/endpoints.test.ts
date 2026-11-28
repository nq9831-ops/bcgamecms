import { afterEach, describe, expect, expectTypeOf, it, vi } from 'vitest'
import type { ApiClient, AuthResult } from '../contract'
import type {
  CreatePayeeInput,
  DepositOrder,
  Enroll2faResult,
  KycReviewStatus,
  KycStatusResponse,
  KycSubmitInput,
  Payee,
  PayeeMethod,
  ProfileSummary,
  PromoItem,
  TwoFaStatus,
  WithdrawalOrder,
  WithdrawInput,
} from '../types'
import { remoteApi } from './endpoints'
import { getAccessToken, setAccessToken } from './token'
import { SUPPORTED_LOCALES, t } from '../../i18n'

// 远端客户端 × bcgame 网关实际契约（W01）的联调回归。

function envelope(data: unknown): Response {
  return new Response(JSON.stringify({ data, meta: { request_id: 'req-1' } }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

function sentBody(call: [string, RequestInit]): Record<string, unknown> {
  return JSON.parse(String(call[1].body)) as Record<string, unknown>
}

function errorEnvelope(code: string, status = 422): Response {
  return new Response(JSON.stringify({ error: { code, message: code } }), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

afterEach(() => {
  vi.unstubAllGlobals()
  setAccessToken(null)
})

describe('W18 DTO contract', () => {
  it('exposes the additive DTO fields and capability method return types', () => {
    expectTypeOf<AuthResult['requires2fa']>().toEqualTypeOf<boolean | undefined>()
    expectTypeOf<WithdrawInput>().toEqualTypeOf<{
      methodId?: string
      payeeId?: string
      amountMinor: number
    }>()
    expectTypeOf<PayeeMethod>().toEqualTypeOf<'bank' | 'alipay' | 'usdt'>()
    expectTypeOf<KycReviewStatus>().toEqualTypeOf<'none' | 'pending' | 'verified' | 'rejected'>()
    expectTypeOf<DepositOrder['status']>().toEqualTypeOf<
      'pending' | 'paid' | 'reviewing' | 'approved' | 'paying' | 'success' | 'failed' | 'refunded' | 'rejected' | 'cancelled'
    >()
    expectTypeOf<WithdrawalOrder['status']>().toEqualTypeOf<DepositOrder['status']>()
    expectTypeOf<Payee>().toMatchTypeOf<{ id: string; method: PayeeMethod; verified: boolean }>()
    expectTypeOf<CreatePayeeInput>().toMatchTypeOf<{ name: string; accountNo: string; method: PayeeMethod }>()
    expectTypeOf<KycSubmitInput>().toMatchTypeOf<{
      level: number
      documentType: 'id_card' | 'passport' | 'driver_license'
      frontFileId: string
      backFileId: string
      selfieFileId: string
    }>()
    expectTypeOf<KycStatusResponse>().toMatchTypeOf<{ status: KycReviewStatus; rejectionReason?: string }>()
    expectTypeOf<TwoFaStatus>().toEqualTypeOf<{ enabled: boolean }>()
    expectTypeOf<Enroll2faResult>().toEqualTypeOf<{ secret: string; otpauthUri: string }>()
    expectTypeOf<NonNullable<ApiClient['auth']['enroll2fa']>>().returns.toEqualTypeOf<Promise<Enroll2faResult>>()
    expectTypeOf<NonNullable<ApiClient['kyc']>>().toMatchTypeOf<{
      getStatus: () => Promise<KycStatusResponse>
      submit: (input: KycSubmitInput) => Promise<KycStatusResponse>
      uploadDocument: (input: {
        kind: 'front' | 'back' | 'selfie'
        file: File
      }) => Promise<{ fileId: string }>
    }>()
    expectTypeOf<NonNullable<ApiClient['wallet']['listDepositOrders']>>().returns.toEqualTypeOf<
      Promise<{ items: DepositOrder[]; nextCursor: string | null; hasMore: boolean }>
    >()
    expectTypeOf<NonNullable<ApiClient['wallet']['listWithdrawalOrders']>>().returns.toEqualTypeOf<
      Promise<{ items: WithdrawalOrder[]; nextCursor: string | null; hasMore: boolean }>
    >()
    expectTypeOf<PromoItem>().toMatchTypeOf<{
      requiredMinor?: number
      accruedMinor?: number
      wageringStatus?: 'active' | 'completed'
    }>()
    expectTypeOf<ProfileSummary>().toMatchTypeOf<{
      phoneMasked?: string
      emailMasked?: string
      vip?: number
    }>()

    const status: KycStatusResponse = { status: 'rejected', rejectionReason: 'blurred' }
    expect(status).toEqual({ status: 'rejected', rejectionReason: 'blurred' })
  })
})

describe('remoteApi.auth（网关契约）', () => {
  it('登录发送 username/password 并落 token，昵称用登录名补齐', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({
        access_token: 'tok-gw',
        token_type: 'Bearer',
        expires_in: 7200,
        user: { id: 'u-1', tenant_id: 't1' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.auth.login({ login: 'alice', password: 'pw-123' })

    expect(result.ok).toBe(true)
    expect(result.session).toMatchObject({
      accessToken: 'tok-gw',
      expiresInSec: 7200,
      requires2fa: false,
      user: { id: 'u-1', nickname: 'alice' },
    })
    expect(getAccessToken()).toBe('tok-gw')
    const call = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(call[0]).toContain('/auth/login')
    expect(sentBody(call)).toEqual({ username: 'alice', password: 'pw-123' })
  })

  it('登录仅在提供 otpCode 时映射 otp_code', async () => {
    const fetchMock = vi.fn().mockResolvedValue(errorEnvelope('INVALID_CODE', 401))
    vi.stubGlobal('fetch', fetchMock)

    await remoteApi.auth.login({ login: 'alice', password: 'pw-123', otpCode: '123456' })

    expect(sentBody(fetchMock.mock.calls[0] as [string, RequestInit])).toEqual({
      username: 'alice',
      password: 'pw-123',
      otp_code: '123456',
    })
  })

  it.each([
    ['UNAUTHORIZED', 'auth.error.unauthenticated'],
    ['TOTP_REQUIRED', 'auth.error.totpRequired'],
    ['INVALID_CODE', 'auth.error.invalidCode'],
  ])('登录错误 %s 映射为 %s', async (code, key) => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope(code, 401)))

    const result = await remoteApi.auth.login({ login: 'alice', password: 'pw-123' })

    expect(result).toEqual({ ok: false, message: key })
  })

  it('注册成功后自动登录换取会话', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(envelope({ user_id: 'u-2' }))
      .mockResolvedValueOnce(
        envelope({
          access_token: 'tok-new',
          expires_in: 3600,
          user: { id: 'u-2', tenant_id: 't1' },
        }),
      )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.auth.register({ login: 'bob', password: 'pw-456' })

    expect(result.ok).toBe(true)
    expect(result.session?.accessToken).toBe('tok-new')
    const register = fetchMock.mock.calls[0] as [string, RequestInit]
    const login = fetchMock.mock.calls[1] as [string, RequestInit]
    expect(register[0]).toContain('/auth/register')
    expect(sentBody(register)).toEqual({ username: 'bob', password: 'pw-456' })
    expect(login[0]).toContain('/auth/login')
    expect(sentBody(login)).toEqual({ username: 'bob', password: 'pw-456' })
  })
})

describe('remoteApi.wallet（网关契约）', () => {
  it('钱包摘要映射扁平余额并优先 CNY', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({
        wallets: [
          {
            currency: 'USD',
            scale: 2,
            available_minor: 1,
            frozen_minor: 0,
            pending_minor: 0,
            bonus_locked_minor: 0,
          },
          {
            currency: 'CNY',
            scale: 2,
            available_minor: 10_000,
            frozen_minor: 500,
            pending_minor: 200,
            bonus_locked_minor: 300,
          },
        ],
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const summary = await remoteApi.wallet.getSummary()

    expect(summary).toEqual({
      currency: 'CNY',
      availableMinor: 10_000,
      lockedMinor: 500,
      pendingMinor: 200,
      bonusMinor: 300,
    })
  })

  it('充值下单携带 currency，无 payUrl 时状态为 pending', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({
        order_id: 'dep-1',
        status: 'PENDING',
        status_text: 'PENDING',
        amount_minor: 5000,
        currency: 'CNY',
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.createDepositOrder({ channelId: 'bank_cn_01', amountMinor: 5000 })

    expect(result).toMatchObject({ ok: true, orderId: 'dep-1', status: 'pending' })
    expect(result.payUrl).toBeUndefined()
    const body = sentBody(fetchMock.mock.calls[0] as [string, RequestInit])
    expect(body).toEqual({ channel_id: 'bank_cn_01', currency: 'CNY', amount_minor: 5000 })
  })

  it('提现下单按网关 payee_id 形状提交', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({ order_id: 'w-1', status: 'PENDING', status_text: 'PENDING' }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 8000 })

    expect(result).toEqual({ ok: true, requestId: 'w-1' })
    const body = sentBody(fetchMock.mock.calls[0] as [string, RequestInit])
    expect(body).toEqual({ payee_id: 'payee-1', currency: 'CNY', amount_minor: 8000, fee_minor: 0 })
  })
})

describe('W18 error-key mapping', () => {
  it.each([
    ['KYC_REQUIRED', 'wallet.withdraw.error.kycRequired'],
    ['TOTP_REQUIRED', 'auth.error.totpRequired'],
    ['INVALID_CODE', 'auth.error.invalidCode'],
    ['WAGERING_UNFULFILLED', 'wallet.withdraw.error.wageringUnfulfilled'],
    ['LIMIT_EXCEEDED', 'wallet.withdraw.error.limitExceeded'],
    ['TOO_FREQUENT', 'wallet.withdraw.error.tooFrequent'],
    ['RISK_DENIED', 'wallet.withdraw.error.riskDenied'],
    ['RISK_REVIEW', 'wallet.withdraw.error.riskReview'],
  ])('提现合规错误 %s 仅映射为 %s，不验证收款账户参数', async (code, key) => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope(code)))

    const result = await remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })

    expect(result).toEqual({ ok: false, message: key })
  })

  it.each([
    ['KYC_REQUIRED', 'wallet.withdraw.error.kycRequired', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['TOTP_REQUIRED', 'auth.error.totpRequired', () => remoteApi.auth.login({ login: 'alice', password: 'pw-123' })],
    ['INVALID_CODE', 'auth.error.invalidCode', () => remoteApi.auth.login({ login: 'alice', password: 'pw-123' })],
    ['WAGERING_UNFULFILLED', 'wallet.withdraw.error.wageringUnfulfilled', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['LIMIT_EXCEEDED', 'wallet.withdraw.error.limitExceeded', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['TOO_FREQUENT', 'wallet.withdraw.error.tooFrequent', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['RISK_DENIED', 'wallet.withdraw.error.riskDenied', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['RISK_REVIEW', 'wallet.withdraw.error.riskReview', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['ALREADY_CLAIMED', 'promo.error.alreadyClaimed', () => remoteApi.promo.claimPromo('promo-1')],
    ['UNAUTHORIZED', 'auth.error.unauthenticated', () => remoteApi.auth.login({ login: 'alice', password: 'pw-123' })],
  ])('错误 %s 映射的 %s 可在所有支持语言中解析', async (code, key, request) => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope(code)))

    const result = await request()

    expect(result).toEqual({ ok: false, message: key })
    if (!result.message) throw new Error('Expected an error message')
    for (const lng of SUPPORTED_LOCALES) {
      const translated = t(result.message, { lng })
      expect(translated, `${lng}: ${result.message}`).not.toBe(result.message)
      expect(translated.trim()).not.toBe('')
    }
  })

  it('活动重复领取错误映射为已有 i18n key', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope('ALREADY_CLAIMED')))

    const result = await remoteApi.promo.claimPromo('promo-1')

    expect(result).toEqual({ ok: false, message: 'promo.error.alreadyClaimed' })
  })
})

describe('remoteApi.profile / game（网关契约）', () => {
  it('个人信息映射 username/kyc_level/vip_level', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        envelope({
          id: 'u-1',
          tenant_id: 't1',
          username: 'alice',
          status: 1,
          kyc_level: 2,
          vip_level: 3,
          locale: 'zh-CN',
          currency: 'CNY',
          registered_at: '2026-11-01T00:00:00Z',
        }),
      ),
    )

    const profile = await remoteApi.profile.getProfile()

    expect(profile).toMatchObject({
      userId: 'u-1',
      nickname: 'alice',
      level: 3,
      kycStatus: 'verified',
      createdAtMs: Date.parse('2026-11-01T00:00:00Z'),
    })
  })

  it('缺桌台上下文的注单直接失败，不发请求', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.game.placeBet({
      tableId: 'table-1',
      roundId: 'round-1',
      market: 'player',
      stakeMinor: 1000,
      currency: 'CNY',
      idempotencyKey: 'k-1',
    })

    expect(result).toEqual({ ok: false, message: 'bet.error.submit' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('下单发送网关必填字段', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(envelope({ bet_id: 'bet-1', status: 'ACCEPTED', status_text: 'ACCEPTED' }))
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.game.placeBet({
      tableId: 'table-1',
      roundId: 'round-1',
      gameId: 'game-1',
      market: 'player',
      odds: '1.95',
      stakeMinor: 1000,
      currency: 'CNY',
      idempotencyKey: 'k-2',
    })

    expect(result).toEqual({ ok: true, betId: 'bet-1' })
    const body = sentBody(fetchMock.mock.calls[0] as [string, RequestInit])
    expect(body).toMatchObject({
      round_id: 'round-1',
      game_id: 'game-1',
      table_id: 'table-1',
      bet_type: 'main.player',
      selection: 'player',
      amount_minor: 1000,
      currency: 'CNY',
      odds: '1.95',
    })
  })
})
