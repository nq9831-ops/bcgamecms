import { afterEach, describe, expect, it, vi } from 'vitest'
import { remoteApi } from './endpoints'
import { getAccessToken, setAccessToken } from './token'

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

afterEach(() => {
  vi.unstubAllGlobals()
  setAccessToken(null)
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
