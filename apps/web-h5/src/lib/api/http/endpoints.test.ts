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
    expectTypeOf<PayeeMethod>().toEqualTypeOf<'bank' | 'alipay' | 'wechat' | 'usdt'>()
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

  it('登录遇到 TOTP_REQUIRED 时要求 2FA 且不写 token', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope('TOTP_REQUIRED', 401)))

    const result = await remoteApi.auth.login({ login: 'alice', password: 'pw-123' })

    expect(result).toEqual({ ok: true, requires2fa: true })
    expect(getAccessToken()).toBeNull()
  })

  it.each([
    ['UNAUTHORIZED', 'auth.error.unauthenticated'],
    ['INVALID_CODE', 'auth.error.invalidCode'],
    ['USERNAME_TAKEN', 'auth.error.usernameTaken'],
    ['ACCOUNT_LOCKED', 'auth.error.accountLocked'],
  ])('登录错误 %s 映射为 %s', async (code, key) => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(errorEnvelope(code, 401)))

    const result = await remoteApi.auth.login({ login: 'alice', password: 'pw-123' })

    expect(result).toEqual({ ok: false, message: key })
  })

  it('注册用户名已占用时返回稳定错误且不自动登录', async () => {
    const fetchMock = vi.fn().mockResolvedValue(errorEnvelope('USERNAME_TAKEN', 409))
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.auth.register({ login: 'demo', password: 'pw-456' })

    expect(result).toEqual({ ok: false, message: 'auth.error.usernameTaken' })
    expect(fetchMock).toHaveBeenCalledTimes(1)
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

  it.each(['PAID', 'paid'])('充值下单保留 %s 已支付状态及可选支付信息', async (status) => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({
        order_id: 'dep-paid',
        status,
        amount_minor: 5000,
        currency: 'CNY',
        pay_url: 'https://pay.example.com/dep-paid',
        balance_after_minor: 15_000,
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.createDepositOrder({ channelId: 'bank_cn_01', amountMinor: 5000 })

    expect(result).toEqual({
      ok: true,
      orderId: 'dep-paid',
      status: 'paid',
      payUrl: 'https://pay.example.com/dep-paid',
      balanceAfterMinor: 15_000,
    })
  })

  it('提现下单按网关 payee_id 形状提交，优先 payeeId', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({ order_id: 'w-1', status: 'PENDING', status_text: 'PENDING' }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.submitWithdraw({
      methodId: 'legacy-method',
      payeeId: 'payee-1',
      amountMinor: 8000,
    })

    expect(result).toEqual({ ok: true, requestId: 'w-1' })
    const body = sentBody(fetchMock.mock.calls[0] as [string, RequestInit])
    expect(body).toEqual({ payee_id: 'payee-1', currency: 'CNY', amount_minor: 8000, fee_minor: 0 })
  })

  it('maps a server-provided withdrawal fee without inventing an ETA', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(
      envelope({ order_id: 'w-fee', status: 'PENDING', status_text: 'PENDING', amount_minor: 8000, fee_minor: 200 }),
    ))

    await expect(remoteApi.wallet.submitWithdraw({ payeeId: 'payee-1', amountMinor: 8000 })).resolves.toEqual({
      ok: true, requestId: 'w-fee', feeMinor: 200,
    })
  })

  it('远端提现不回退到 methodId', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({ order_id: 'w-1', status: 'PENDING', status_text: 'PENDING' }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await remoteApi.wallet.submitWithdraw({ methodId: 'legacy-method', amountMinor: 8000 })

    expect(sentBody(fetchMock.mock.calls[0] as [string, RequestInit])).toEqual({
      currency: 'CNY',
      amount_minor: 8000,
      fee_minor: 0,
    })
  })
})

describe('remoteApi 2FA（网关契约）', () => {
  it.each([
    ['enroll2fa', undefined, '/auth/2fa/enroll', undefined],
    ['activate2fa', '123456', '/auth/2fa/activate', { code: '123456' }],
    ['disable2fa', '654321', '/auth/2fa/disable', { code: '654321' }],
  ] as const)('%s 使用约定路径与请求体', async (method, code, path, body) => {
    const data = method === 'enroll2fa' ? { secret: 'secret', otpauth_uri: 'otpauth://totp' } : { enabled: true }
    const fetchMock = vi.fn().mockResolvedValue(envelope(data))
    vi.stubGlobal('fetch', fetchMock)
    const auth = remoteApi.auth
    if (!auth.enroll2fa || !auth.activate2fa || !auth.disable2fa) throw new Error('Expected 2FA capabilities')

    const result = await (method === 'enroll2fa'
      ? auth.enroll2fa()
      : method === 'activate2fa'
        ? auth.activate2fa(code!)
        : auth.disable2fa(code!))

    expect(result).toEqual(method === 'enroll2fa' ? { secret: 'secret', otpauthUri: 'otpauth://totp' } : { enabled: true })
    const call = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(call[0]).toBe(`http://api.test/v1${path}`)
    expect(call[1].method).toBe('POST')
    expect(call[1].body).toBe(body === undefined ? undefined : JSON.stringify(body))
  })

  it('读取 2FA 状态', async () => {
    const fetchMock = vi.fn().mockResolvedValue(envelope({ enabled: true }))
    vi.stubGlobal('fetch', fetchMock)

    await remoteApi.auth.get2faStatus?.()

    const call = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(call[0]).toBe('http://api.test/v1/auth/2fa')
    expect(call[1].method).toBe('GET')
  })
})

describe('remoteApi.kyc（网关契约）', () => {
  it('上传证件使用 FormData 原样传递 kind/file 并映射 file_id', async () => {
    const fetchMock = vi.fn().mockResolvedValue(envelope({ file_id: 'file-front' }))
    vi.stubGlobal('fetch', fetchMock)
    const kyc = remoteApi.kyc
    if (!kyc) throw new Error('Expected KYC capabilities')
    const file = new File(['image'], 'front.png', { type: 'image/png' })

    const result = await kyc.uploadDocument({ kind: 'front', file })

    expect(result).toEqual({ fileId: 'file-front' })
    const call = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(call[0]).toBe('http://api.test/v1/kyc/files')
    expect(call[1].method).toBe('POST')
    expect(call[1].body).toBeInstanceOf(FormData)
    const form = call[1].body as FormData
    expect(form.get('kind')).toBe('front')
    expect(form.get('file')).toBe(file)
    expect((call[1].headers as Record<string, string>)['Content-Type']).toBeUndefined()
  })

  it('提交 KYC 映射完整 snake_case 请求与响应', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      envelope({
        status: 'PENDING',
        level: 2,
        document_type: 'id_card',
        document_number_masked: '1234',
        name: 'Alice',
        rejection_reason: 'blurred',
        updated_at: '2026-11-02T03:04:05Z',
      }),
    )
    vi.stubGlobal('fetch', fetchMock)
    const kyc = remoteApi.kyc
    if (!kyc) throw new Error('Expected KYC capabilities')

    const result = await kyc.submit({
      level: 2,
      documentType: 'id_card',
      documentNumber: '123456',
      name: 'Alice',
      frontFileId: 'front-1',
      backFileId: 'back-1',
      selfieFileId: 'selfie-1',
    })

    expect(result).toEqual({
      status: 'pending',
      level: 2,
      documentType: 'id_card',
      documentNumberMasked: '1234',
      name: 'Alice',
      rejectionReason: 'blurred',
      updatedAtMs: Date.parse('2026-11-02T03:04:05Z'),
    })
    const call = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(call[0]).toBe('http://api.test/v1/kyc')
    expect(call[1].method).toBe('POST')
    expect(sentBody(call)).toEqual({
      level: 2,
      document_type: 'id_card',
      document_number: '123456',
      name: 'Alice',
      front_file_id: 'front-1',
      back_file_id: 'back-1',
      selfie_file_id: 'selfie-1',
    })
  })

  it('读取 KYC 状态，缺省可选字段保持缺省', async () => {
    const fetchMock = vi.fn().mockResolvedValue(envelope({ status: 'REJECTED' }))
    vi.stubGlobal('fetch', fetchMock)
    const kyc = remoteApi.kyc
    if (!kyc) throw new Error('Expected KYC capabilities')

    await expect(kyc.getStatus()).resolves.toEqual({ status: 'rejected' })

    expect(fetchMock.mock.calls[0]?.[0]).toBe('http://api.test/v1/kyc')
  })
})

describe('remoteApi.wallet orders/payees（网关契约）', () => {
  it('充值订单列表携带 status/cursor/limit 并映射响应', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({
        data: [{ order_id: 'dep-1', channel_id: 'channel-1', amount_minor: 5000, currency: 'CNY', status: 'PAID', created_at: '2026-11-02T03:04:05Z' }],
        meta: { next_cursor: 'next-dep', has_more: true },
      }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    )
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.listDepositOrders?.({ status: 'paid', cursor: 'cursor-dep', limit: 20 })

    expect(result).toEqual({
      items: [{ id: 'dep-1', channelId: 'channel-1', amountMinor: 5000, currency: 'CNY', status: 'paid', createdAtMs: Date.parse('2026-11-02T03:04:05Z') }],
      nextCursor: 'next-dep',
      hasMore: true,
    })
    expect(fetchMock.mock.calls[0]?.[0]).toBe('http://api.test/v1/deposits?status=paid&cursor=cursor-dep&limit=20')
  })

  it('充值订单详情不存在时返回 null', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(envelope({ order_id: 'dep-1', channel_id: 'channel-1', amount_minor: 5000, currency: 'CNY', status: 'PENDING', created_at: '2026-11-02T03:04:05Z' }))
      .mockResolvedValueOnce(errorEnvelope('NOT_FOUND', 404))
    vi.stubGlobal('fetch', fetchMock)

    await expect(remoteApi.wallet.getDepositOrder?.('dep-1')).resolves.toEqual({
      id: 'dep-1', channelId: 'channel-1', amountMinor: 5000, currency: 'CNY', status: 'pending', createdAtMs: Date.parse('2026-11-02T03:04:05Z'),
    })
    await expect(remoteApi.wallet.getDepositOrder?.('missing')).resolves.toBeNull()
    expect(fetchMock.mock.calls[0]?.[0]).toBe('http://api.test/v1/deposits/dep-1')
  })

  it('提现订单列表携带分页参数并映射响应', async () => {
    const fetchMock = vi.fn().mockResolvedValue(envelope([
      { order_id: 'w-1', payee_id: 'payee-1', amount_minor: 8000, fee_minor: 200, currency: 'CNY', status: 'PAYING', created_at: '2026-11-02T03:04:05Z' },
    ]))
    vi.stubGlobal('fetch', fetchMock)

    const result = await remoteApi.wallet.listWithdrawalOrders?.({ status: 'paying', cursor: 'cursor-w', limit: 10 })

    expect(result?.items).toEqual([
      { id: 'w-1', payeeId: 'payee-1', amountMinor: 8000, feeMinor: 200, currency: 'CNY', status: 'paying', createdAtMs: Date.parse('2026-11-02T03:04:05Z') },
    ])
    expect(fetchMock.mock.calls[0]?.[0]).toBe('http://api.test/v1/withdrawals?cursor=cursor-w&limit=10&status=paying')
  })

  it('收款账户列表/创建/删除遵循约定路径和请求体', async () => {
    const payee = { id: 'payee-1', name: 'Alice', account_masked: '**** 1234', method: 'WECHAT', verified: true, created_at: '2026-11-02T03:04:05Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(envelope([payee]))
      .mockResolvedValueOnce(envelope(payee))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)
    const wallet = remoteApi.wallet

    await expect(wallet.listPayees?.()).resolves.toEqual([
      { id: 'payee-1', name: 'Alice', accountMasked: '**** 1234', method: 'wechat', verified: true, createdAtMs: Date.parse('2026-11-02T03:04:05Z') },
    ])
    await expect(wallet.createPayee?.({ name: 'Alice', accountNo: '62221234', method: 'wechat' })).resolves.toMatchObject({ id: 'payee-1', method: 'wechat' })
    await expect(wallet.deletePayee?.('payee-1')).resolves.toBeUndefined()

    const list = fetchMock.mock.calls[0] as [string, RequestInit]
    const create = fetchMock.mock.calls[1] as [string, RequestInit]
    const remove = fetchMock.mock.calls[2] as [string, RequestInit]
    expect(list[0]).toBe('http://api.test/v1/payees')
    expect(create[0]).toBe('http://api.test/v1/payees')
    expect(create[1].method).toBe('POST')
    expect(sentBody(create)).toEqual({ name: 'Alice', account_no: '62221234', method: 'wechat' })
    expect(remove[0]).toBe('http://api.test/v1/payees/payee-1')
    expect(remove[1].method).toBe('DELETE')
  })
})

describe('W18 error-key mapping', () => {
  it.each([
    ['KYC_REQUIRED', 'wallet.withdraw.error.kycRequired'],
    ['TOTP_REQUIRED', 'auth.error.totpRequired'],
    ['INVALID_CODE', 'auth.error.invalidCode'],
    ['USERNAME_TAKEN', 'auth.error.usernameTaken'],
    ['ACCOUNT_LOCKED', 'auth.error.accountLocked'],
    ['PAYEE_NOT_VERIFIED', 'wallet.withdraw.error.payeeNotVerified'],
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
    ['TOTP_REQUIRED', 'auth.error.totpRequired', () => remoteApi.wallet.submitWithdraw({ payeeId: 'payee-1', amountMinor: 1000 })],
    ['INVALID_CODE', 'auth.error.invalidCode', () => remoteApi.auth.login({ login: 'alice', password: 'pw-123' })],
    ['USERNAME_TAKEN', 'auth.error.usernameTaken', () => remoteApi.auth.register({ login: 'alice', password: 'pw-123' })],
    ['ACCOUNT_LOCKED', 'auth.error.accountLocked', () => remoteApi.auth.login({ login: 'alice', password: 'pw-123' })],
    ['PAYEE_NOT_VERIFIED', 'wallet.withdraw.error.payeeNotVerified', () => remoteApi.wallet.submitWithdraw({ payeeId: 'payee-1', amountMinor: 1000 })],
    ['WAGERING_UNFULFILLED', 'wallet.withdraw.error.wageringUnfulfilled', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['LIMIT_EXCEEDED', 'wallet.withdraw.error.limitExceeded', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['TOO_FREQUENT', 'wallet.withdraw.error.tooFrequent', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['RISK_DENIED', 'wallet.withdraw.error.riskDenied', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['RISK_REVIEW', 'wallet.withdraw.error.riskReview', () => remoteApi.wallet.submitWithdraw({ methodId: 'payee-1', amountMinor: 1000 })],
    ['ALREADY_CLAIMED', 'promo.error.alreadyClaimed', () => remoteApi.promo.claimPromo('promo-1')],
    ['PROMO_EXPIRED', 'promo.error.expired', () => remoteApi.promo.claimPromo('promo-1')],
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

describe('remoteApi.promo（网关契约）', () => {
  const promo = {
    id: 'promo-1', title: 'Bonus', description: 'Deposit bonus', tag: 'welcome',
    reward: { amount_minor: 1000, currency: 'CNY' }, ends_at: '2026-11-30T00:00:00Z',
    claimed: true, progress: 50, required_minor: 2000, accrued_minor: 1000, wagering_status: 'active',
  }

  it('活动映射打码进度与领取状态', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(envelope([promo])))

    const result = await remoteApi.promo.listPromos()

    expect(result).toEqual([{
      id: 'promo-1', title: 'Bonus', description: 'Deposit bonus', tag: 'welcome',
      rewardMinor: 1000, currency: 'CNY', endsAtMs: Date.parse('2026-11-30T00:00:00Z'),
      claimed: true, progress: 50, requiredMinor: 2000, accruedMinor: 1000, wageringStatus: 'active',
    }])
  })

  it('活动兼容缺少新增字段的旧响应', async () => {
    const { required_minor: _required, accrued_minor: _accrued, wagering_status: _status, ...legacy } = promo
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(envelope([legacy])))

    const result = await remoteApi.promo.listPromos()

    expect(result[0]).not.toHaveProperty('requiredMinor')
    expect(result[0]).not.toHaveProperty('accruedMinor')
    expect(result[0]).not.toHaveProperty('wageringStatus')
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
          phone_masked: '138****0000',
          email_masked: 'a****@example.com',
          vip: 3,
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
      phoneMasked: '138****0000',
      emailMasked: 'a****@example.com',
      vip: 3,
    })
  })

  it('个人信息兼容缺少掩码与 vip 的旧响应', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(envelope({
      id: 'u-1', tenant_id: 't1', username: 'alice', status: 1, kyc_level: 0,
      vip_level: 0, locale: 'zh-CN', currency: 'CNY', registered_at: '2026-11-01T00:00:00Z',
    })))

    const result = await remoteApi.profile.getProfile()

    expect(result).not.toHaveProperty('phoneMasked')
    expect(result).not.toHaveProperty('emailMasked')
    expect(result).not.toHaveProperty('vip')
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
