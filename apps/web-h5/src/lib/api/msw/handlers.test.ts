// @vitest-environment node
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { remoteApi } from '../http/endpoints'
import { clearSession, getAccessToken } from '../http/token'
import * as authMock from '../mock/auth'
import * as kycMock from '../mock/kyc'
import * as promoMock from '../mock/promo'
import * as responsibleMock from '../mock/responsible'
import { resetPlacedBets } from '../mock/records'
import * as securityMock from '../mock/security'
import * as walletMock from '../mock/wallet'
import { server } from './server'

// msw 冒烟：远程 API 客户端 ↔ handler ↔ 既有 mock 数据全链路。
// onUnhandledFrame=error 保证 api.* 暴露的接口都有 handler（新增接口未 mock 会立刻失败）。
beforeAll(() => server.listen({ onUnhandledFrame: 'error' }))
beforeEach(async () => {
  await remoteApi.auth.login({ login: 'demo', password: 'secret' })
})
afterEach(() => {
  server.resetHandlers()
  resetPlacedBets()
  authMock.resetAuth()
  kycMock.resetKyc()
  walletMock.resetWallet()
  securityMock.resetSecurity()
  promoMock.resetPromos()
  responsibleMock.resetResponsible()
  clearSession()
})
afterAll(() => server.close())

describe('msw handlers 冒烟', () => {
  it('错误响应使用 Go 扁平包络并携带 request_id', async () => {
    const response = await fetch('http://api.test/v1/games/missing-game')
    const body = await response.json() as { code?: string; request_id?: string; error?: unknown }

    expect(response.status).toBe(404)
    expect(body.code).toBe('GAME_NOT_FOUND')
    expect(body.request_id).toBeTruthy()
    expect(body.error).toBeUndefined()
  })

  it('受保护端点要求有效 Bearer access token', async () => {
    clearSession()
    const response = await fetch('http://api.test/v1/me')
    const body = await response.json() as { code?: string }

    expect(response.status).toBe(401)
    expect(body.code).toBe('UNAUTHENTICATED')
  })

  it('logout 撤销当前 token family', async () => {
    const signed = await remoteApi.auth.login({ login: 'logout-user', password: 'secret' })
    const accessToken = signed.session?.accessToken
    const refreshToken = signed.session?.refreshToken
    expect(accessToken).toBeTruthy()
    expect(refreshToken).toBeTruthy()
    const logout = await fetch('http://api.test/v1/auth/logout', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${accessToken}` },
      body: JSON.stringify({ refresh_token: refreshToken }),
    })
    expect(logout.status).toBe(204)
    const me = await fetch('http://api.test/v1/me', { headers: { Authorization: `Bearer ${accessToken}` } })
    expect(me.status).toBe(401)
  })

  it('私有钱包端点拒绝无效 access token', async () => {
    const response = await fetch('http://api.test/v1/wallets', {
      headers: { Authorization: 'Bearer invalid-access-token' },
    })
    expect(response.status).toBe(401)
    expect((await response.json() as { code?: string }).code).toBe('UNAUTHENTICATED')
  })

  it('refresh 轮换 token pair，旧 refresh 重放被拒绝且新 access 可鉴权', async () => {
    const signed = await remoteApi.auth.login({ login: 'refresh-user', password: 'secret' })
    const refreshToken = signed.session?.refreshToken
    expect(refreshToken).toBeTruthy()
    if (!refreshToken) return

    const refreshed = await fetch('http://api.test/v1/auth/refresh', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: refreshToken }),
    })
    const refreshedBody = await refreshed.json() as {
      data?: { access_token?: string; refresh_token?: string; token_type?: string }
    }
    expect(refreshed.status).toBe(200)
    expect(refreshedBody.data?.access_token).toBeTruthy()
    expect(refreshedBody.data?.refresh_token).toBeTruthy()
    expect(refreshedBody.data?.access_token).not.toBe(refreshToken)
    expect(refreshedBody.data?.refresh_token).not.toBe(refreshToken)
    expect(refreshedBody.data?.token_type).toBe('Bearer')

    const replay = await fetch('http://api.test/v1/auth/refresh', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: refreshToken }),
    })
    expect(replay.status).toBe(401)
    expect((await replay.json() as { code?: string }).code).toBe('REFRESH_REUSED')

    const me = await fetch('http://api.test/v1/me', {
      headers: { Authorization: `Bearer ${refreshedBody.data?.access_token}` },
    })
    expect(me.status).toBe(200)

    const logout = await fetch('http://api.test/v1/auth/logout', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: refreshToken }),
    })
    expect(logout.status).toBe(204)
    const revoked = await fetch('http://api.test/v1/me', {
      headers: { Authorization: `Bearer ${refreshedBody.data?.access_token}` },
    })
    expect(revoked.status).toBe(401)
  })

  it('MSW 提现按收款账户通道计算并回显手续费，不读取客户端 fee', async () => {
    const payee = await remoteApi.wallet.createPayee({ name: 'Fee Payee', accountNo: '6222021234567890', method: 'alipay' })
    const response = await fetch('http://api.test/v1/withdrawals', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${getAccessToken()}`,
        'Idempotency-Key': 'msw-server-fee',
      },
      body: JSON.stringify({
        method_id: 'wm-alipay', payee_id: payee.id, currency: 'CNY', amount_minor: 10_000, fee_minor: 1,
      }),
    })
    const body = await response.json() as { data?: { fee_minor?: number } }

    expect(response.status).toBe(201)
    expect(body.data?.fee_minor).toBe(100)
  })

  it('登录（网关 username 契约）签发 token 并落本地', async () => {
    const signed = await remoteApi.auth.login({ login: 'demo', password: 'secret' })
    expect(signed.ok).toBe(true)
    expect(signed.session?.requires2fa).toBe(false)
    expect(signed.session?.user.nickname).toBe('demo')
    expect(getAccessToken()).toBe(signed.session?.accessToken)
  })

  it('注册直接返回 access/refresh token pair', async () => {
    const registered = await remoteApi.auth.register({ login: 'newbie', password: 'pw-123456' })
    expect(registered.ok).toBe(true)
    expect(registered.session?.accessToken).toBeTruthy()
    expect(registered.session?.refreshToken).toBeTruthy()
    expect(getAccessToken()).toBe(registered.session?.accessToken)
  })

  it('2FA 已启用时注册成功但自动登录返回 OTP 挑战', async () => {
    securityMock.seedTwoFaEnabled(true)
    clearSession()

    const response = await fetch('http://api.test/v1/auth/register', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username: 'newbie-2fa', password: 'pw-123456' }),
    })
    expect(response.status).toBe(401)
    expect(await response.json()).toMatchObject({ code: 'TOTP_REQUIRED' })

    const registered = await remoteApi.auth.register({ login: 'newbie-2fa', password: 'pw-123456' })
    expect(registered).toEqual({ ok: true, requires2fa: true })
    expect(getAccessToken()).toBeNull()

    const signed = await remoteApi.auth.login({
      login: 'newbie-2fa',
      password: 'pw-123456',
      otpCode: '123456',
    })
    expect(signed.ok).toBe(true)
    expect(signed.session?.user.nickname).toBe('newbie-2fa')
    expect(getAccessToken()).toBe(signed.session?.accessToken)
  })

  it('远端 2FA 明确不可用（网关未实现）', async () => {
    const result = await remoteApi.auth.verify2fa({ challengeId: 'demo', code: '123456' })
    expect(result).toEqual({ ok: false, message: 'auth.error.unavailable' })
  })

  it('钱包摘要读取网关形状的扁平余额', async () => {
    const summary = await remoteApi.wallet.getSummary()
    expect(summary.currency).toBe('CNY')
    expect(summary.availableMinor).toBeTypeOf('number')
    expect(summary.bonusMinor).toBeTypeOf('number')
  })

  it('注单 cursor 分页：两页取全 10 条，hasMore/next_cursor 正确', async () => {
    const first = await remoteApi.records.listBets({ limit: 5 })
    expect(first.items).toHaveLength(5)
    expect(first.hasMore).toBe(true)
    expect(first.nextCursor).not.toBeNull()

    const second = await remoteApi.records.listBets({ limit: 5, cursor: first.nextCursor })
    expect(second.items).toHaveLength(5)
    expect(second.hasMore).toBe(false)
    expect(second.nextCursor).toBeNull()

    const ids = new Set([...first.items, ...second.items].map((bet) => bet.id))
    expect(ids.size).toBe(10)
    // 时间倒序 + 毫秒时间戳还原
    expect(first.items[0]!.createdAtMs).toBeGreaterThanOrEqual(first.items[1]!.createdAtMs)
  })

  it('注单状态/日期过滤：settled 仅 won+lost', async () => {
    const settled = await remoteApi.records.listBets({ status: 'settled', limit: 50 })
    expect(settled.items).toHaveLength(6)
    expect(settled.items.every((bet) => bet.status === 'won' || bet.status === 'lost')).toBe(true)

    const maybe = await remoteApi.records.listBets({ status: 'pending' })
    expect(maybe.items).toHaveLength(2)
  })

  it('钱包流水 type 过滤 + 分页（充值/提现 Tab 数据源）', async () => {
    const deposits = await remoteApi.wallet.listTransactions({ type: 'deposit', limit: 1 })
    expect(deposits.items).toHaveLength(1)
    expect(deposits.items[0]!.type).toBe('deposit')
    expect(deposits.hasMore).toBe(true)

    const withdrawals = await remoteApi.wallet.listTransactions({ type: 'withdraw', limit: 50 })
    expect(withdrawals.items.length).toBe(2)
    expect(withdrawals.items.every((tx) => tx.type === 'withdraw')).toBe(true)
    expect(withdrawals.hasMore).toBe(false)
  })

  it('下单 → 轮询 getBet：pending 后按模拟结果结算并进入记录列表', async () => {
    const placed = await remoteApi.game.placeBet({
      tableId: 'baccarat-01',
      roundId: 'R-20261128-0891',
      gameId: 'speed-baccarat',
      market: 'banker',
      odds: '1.95',
      stakeMinor: 1_000,
      currency: 'CNY',
      idempotencyKey: 'test-place-1',
    })
    expect(placed.ok).toBe(true)
    const betId = placed.betId!

    const first = await remoteApi.records.getBet(betId)
    expect(first?.status).toBe('pending')

    const second = await remoteApi.records.getBet(betId)
    expect(second?.status).not.toBe('pending')
    expect(second?.settledAtMs).toBeTypeOf('number')

    const list = await remoteApi.records.listBets({ limit: 50 })
    expect(list.items[0]!.id).toBe(betId)
    expect(list.items).toHaveLength(11)
  })

  it('错误包络 → 类型化错误：未知桌台/超限充值', async () => {
    const bet = await remoteApi.game.placeBet({
      tableId: 'missing-table',
      roundId: 'R-x',
      gameId: 'speed-baccarat',
      market: 'player',
      odds: '1.95',
      stakeMinor: 1_000,
      currency: 'CNY',
      idempotencyKey: 'test-place-2',
    })
    expect(bet).toEqual({ ok: false, message: 'game.error.tableNotFound' })

    expect(await remoteApi.game.getTable('missing-table')).toBeNull()

    const deposit = await remoteApi.wallet.createDepositOrder({
      channelId: 'dc-bank-quick',
      amountMinor: 1,
    })
    expect(deposit).toMatchObject({ ok: false, message: 'wallet.error.amountOutOfRange' })
  })

  it('充值/提现成功路径与活动领取幂等错误', async () => {
    const deposit = await remoteApi.wallet.createDepositOrder({
      channelId: 'dc-bank-quick',
      amountMinor: 10_000,
    })
    expect(deposit).toMatchObject({ ok: true, orderId: 'DEP-20261128-0001', status: 'pending' })
    // 网关不返回支付链接，由通道回调驱动确认。
    expect(deposit.payUrl).toBeUndefined()

    const payee = await remoteApi.wallet.createPayee({
      name: 'Demo Payee',
      accountNo: '6222021234567890',
      method: 'alipay',
    })
    const withdraw = await remoteApi.wallet.submitWithdraw({
      payeeId: payee.id,
      methodId: 'wm-alipay',
      amountMinor: 10_000,
    })
    expect(withdraw).toMatchObject({ ok: true, requestId: 'WDR-20261128-0001' })
    const withdrawalOrders = await remoteApi.wallet.listWithdrawalOrders({ status: 'pending' })
    expect(withdrawalOrders.items).toEqual([
      expect.objectContaining({
        id: withdraw.requestId,
        payeeId: payee.id,
        amountMinor: 10_000,
        status: 'pending',
      }),
    ])

    const claimed = await remoteApi.promo.claimPromo('p-weekend-rebate')
    expect(claimed).toMatchObject({ ok: false, message: 'promo.error.alreadyClaimed' })
  })

  it('提现 step-up TOTP 经 MSW 传递并返回稳定错误码', async () => {
    securityMock.seedTwoFaEnabled(true)
    const payee = await remoteApi.wallet.createPayee({
      name: 'OTP Payee',
      accountNo: '6222021234567890',
      method: 'alipay',
    })

    expect(await remoteApi.wallet.submitWithdraw({ payeeId: payee.id, methodId: 'wm-alipay', amountMinor: 10_000 })).toEqual({
      ok: false,
      message: 'auth.error.totpRequired',
    })
    expect(await remoteApi.wallet.submitWithdraw({
      payeeId: payee.id,
      methodId: 'wm-alipay',
      amountMinor: 10_000,
      otpCode: '000000',
    })).toEqual({ ok: false, message: 'auth.error.invalidCode' })
    expect(await remoteApi.wallet.submitWithdraw({
      payeeId: payee.id,
      methodId: 'wm-alipay',
      amountMinor: 10_000,
      otpCode: '123456',
    })).toMatchObject({ ok: true })
  })

  it('大厅/资料/代理读取全部经 handler', async () => {
    expect((await remoteApi.lobby.listGames()).length).toBeGreaterThan(0)
    expect((await remoteApi.lobby.searchGames('百家乐')).length).toBeGreaterThan(0)
    expect((await remoteApi.lobby.getBanners())[0]!.imageUrl).toContain('/banners/')
    expect((await remoteApi.lobby.getCmsBanners())[0]!.type).toBe('banner')
    expect((await remoteApi.profile.getProfile()).userId).toBe('U20261128')
    expect((await remoteApi.agent.listDownlines()).length).toBeGreaterThan(0)
    expect((await remoteApi.agent.listReport({ days: 3 })).length).toBe(3)
  })

  it('2FA 状态、 enrollment、激活与登录挑战形成完整闭环', async () => {
    expect(await remoteApi.auth.get2faStatus()).toEqual({ enabled: false })

    const enrollment = await remoteApi.auth.enroll2fa()
    expect(enrollment.secret).toBeTruthy()
    expect(enrollment.otpauthUri).toContain('otpauth://totp/')

    expect(await remoteApi.auth.activate2fa('123456')).toEqual({ enabled: true })
    expect(await remoteApi.auth.get2faStatus()).toEqual({ enabled: true })

    clearSession()
    const challenge = await remoteApi.auth.login({ login: 'demo', password: 'secret' })
    expect(challenge).toEqual({ ok: true, requires2fa: true })
    expect(getAccessToken()).toBeNull()

    const signed = await remoteApi.auth.login({
      login: 'demo',
      password: 'secret',
      otpCode: '123456',
    })
    expect(signed.ok).toBe(true)
    expect(signed.session?.requires2fa).toBe(false)
    expect(getAccessToken()).toBe(signed.session?.accessToken)

    expect(await remoteApi.auth.disable2fa('123456')).toEqual({ enabled: false })
    expect(await remoteApi.auth.login({ login: 'demo', password: 'secret' })).toMatchObject({
      ok: true,
      session: { requires2fa: false },
    })
  })

  it('KYC multipart 上传三类文件后提交为 pending', async () => {
    const kinds = ['front', 'back', 'selfie'] as const
    const fileIds: Record<(typeof kinds)[number], string> = {
      front: '',
      back: '',
      selfie: '',
    }
    for (const kind of kinds) {
      const uploaded = await remoteApi.kyc.uploadDocument({
        kind,
        file: new File([`${kind}-document`], `${kind}.png`, { type: 'image/png' }),
      })
      expect(uploaded.fileId).toBeTruthy()
      fileIds[kind] = uploaded.fileId
    }

    const submitted = await remoteApi.kyc.submit({
      level: 2,
      documentType: 'id_card',
      documentNumber: '110101199001011234',
      name: '张三',
      frontFileId: fileIds.front,
      backFileId: fileIds.back,
      selfieFileId: fileIds.selfie,
    })
    expect(submitted).toMatchObject({
      status: 'pending',
      level: 2,
      documentType: 'id_card',
      documentNumberMasked: '**************1234',
      name: '张三',
    })
    expect(await remoteApi.kyc.getStatus()).toEqual(submitted)
  })

  it('KYC 驳回状态返回拒绝原因', async () => {
    kycMock.seedKycStatus({
      status: 'rejected',
      rejectionReason: 'document.unreadable',
      updatedAtMs: Date.parse('2026-11-29T00:00:00.000Z'),
    })

    expect(await remoteApi.kyc.getStatus()).toEqual({
      status: 'rejected',
      rejectionReason: 'document.unreadable',
      updatedAtMs: Date.parse('2026-11-29T00:00:00.000Z'),
    })
  })

  it('收款账户创建、掩码列表和删除后不可见', async () => {
    const created = await remoteApi.wallet.createPayee({
      name: 'Alice',
      accountNo: '6222021234567890',
      method: 'bank',
    })
    expect(created).toMatchObject({
      name: 'Alice',
      accountMasked: '**** 7890',
      method: 'bank',
      verified: false,
    })

    const listed = await remoteApi.wallet.listPayees()
    expect(listed).toEqual([created])

    const submitted = await remoteApi.wallet.submitPayeeVerification(created.id)
    expect(submitted.verificationId).toBeTruthy()
    expect(await remoteApi.wallet.getPayeeVerification(created.id)).toMatchObject({ payeeId: created.id, status: 1 })

    await remoteApi.wallet.deletePayee(created.id)
    expect(await remoteApi.wallet.listPayees()).toEqual([])
  })

  it.each([
    ['KYC_REQUIRED', 422],
    ['TOTP_REQUIRED', 422],
    ['WAGERING_UNFULFILLED', 422],
    ['LIMIT_EXCEEDED', 422],
    ['TOO_FREQUENT', 429],
    ['RISK_DENIED', 403],
    ['RISK_REVIEW', 403],
  ] as const)('提现合规失败 %s 返回稳定状态和错误码', async (code, status) => {
    const payee = await remoteApi.wallet.createPayee({
      name: 'Compliance Payee',
      accountNo: '6222021234567890',
      method: 'bank',
    })
    walletMock.seedWithdrawalComplianceFailure(code)

    const response = await fetch('http://api.test/v1/withdrawals', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${getAccessToken()}` },
      body: JSON.stringify({
        method_id: 'wm-bank',
        payee_id: payee.id,
        currency: 'CNY',
        amount_minor: 10_000,
      }),
    })
    const body = (await response.json()) as { code?: string }

    expect(response.status).toBe(status)
    expect(body.code).toBe(code)
  })

  it('领取活动后列表刷新 claimed 与 wagering 字段', async () => {
    expect(await remoteApi.promo.claimPromo('p-first-deposit')).toEqual({ ok: true })

    const promo = (await remoteApi.promo.listPromos()).find((item) => item.id === 'p-first-deposit')
    expect(promo).toMatchObject({
      claimed: true,
      requiredMinor: 188_800,
      accruedMinor: 188_800,
      wageringStatus: 'completed',
    })
  })

  it('微信收款账户使用 CNY 提现配置', async () => {
    const payee = await remoteApi.wallet.createPayee({
      name: 'WeChat Payee',
      accountNo: 'wxpay-alice',
      method: 'wechat',
    })

    const result = await remoteApi.wallet.submitWithdraw({
      payeeId: payee.id,
      methodId: 'wm-wechat',
      amountMinor: 10_000,
    })

    expect(result).toMatchObject({ ok: true })
    expect((await remoteApi.wallet.listWithdrawalOrders({ status: 'pending' })).items[0]).toMatchObject({
      payeeId: payee.id,
      currency: 'CNY',
      feeMinor: 100,
    })
  })

  it('充值订单创建后列表和详情返回同一订单与状态', async () => {
    const created = await remoteApi.wallet.createDepositOrder({
      channelId: 'dc-bank-quick',
      amountMinor: 10_000,
    })
    expect(created.ok).toBe(true)

    const order = await remoteApi.wallet.getDepositOrder(created.orderId!)
    expect(order).toMatchObject({
      id: created.orderId,
      channelId: 'dc-bank-quick',
      amountMinor: 10_000,
      currency: 'CNY',
      status: 'pending',
    })

    const listed = await remoteApi.wallet.listDepositOrders({ status: 'pending' })
    expect(listed.items).toEqual([order])
  })

  it('usdt_trc20 未就绪：POST /deposits 返回 503 CHAIN_COLLECTION_UNAVAILABLE 并映射为不可用文案', async () => {
    const response = await rgFetch('/deposits', {
      channel_id: 'usdt_trc20',
      currency: 'USDT',
      amount_minor: 10_000,
    })

    expect(response.status).toBe(503)
    expect((await response.json() as { code?: string }).code).toBe('CHAIN_COLLECTION_UNAVAILABLE')

    const deposit = await remoteApi.wallet.createDepositOrder({
      channelId: 'usdt_trc20',
      amountMinor: 10_000,
    })
    expect(deposit).toEqual({ ok: false, message: 'wallet.deposit.error.chainUnavailable' })
  })

  it('usdt_trc20 已配置收款地址：wire 响应携带链上三字段并映射回 camel', async () => {
    walletMock.setTrc20CollectionAddress('TQuTA1ExampleTrc20CollectionAddress')

    const response = await rgFetch('/deposits', {
      channel_id: 'usdt_trc20',
      currency: 'USDT',
      amount_minor: 10_500_000,
    })
    const body = await response.json() as { data?: Record<string, unknown> }

    expect(response.status).toBe(200)
    expect(body.data).toMatchObject({
      status: 'PENDING',
      amount_minor: 10_500_000,
      currency: 'USDT',
      pay_address: 'TQuTA1ExampleTrc20CollectionAddress',
      chain: 'trc20',
      pay_amount_minor: 10_500_000,
    })
    // 网关链上分支与法币分支一样输出 status_text（handlers_money.go）。
    expect(body.data?.status_text).toBe('PENDING')
    expect(body.data?.order_id).toBeTruthy()

    const deposit = await remoteApi.wallet.createDepositOrder({
      channelId: 'usdt_trc20',
      amountMinor: 10_500_000,
    })
    expect(deposit).toMatchObject({
      ok: true,
      payAddress: 'TQuTA1ExampleTrc20CollectionAddress',
      chain: 'trc20',
      payAmountMinor: 10_500_000,
    })
  })

  it('法币通道 wire 响应形态不变：不含链上收款字段', async () => {
    const response = await rgFetch('/deposits', {
      channel_id: 'dc-bank-quick',
      currency: 'CNY',
      amount_minor: 10_000,
    })
    const body = await response.json() as { data?: Record<string, unknown> }

    expect(response.status).toBe(200)
    expect(body.data).toMatchObject({ order_id: 'DEP-20261128-0001', status: 'PENDING', currency: 'CNY' })
    expect(body.data?.pay_address).toBeUndefined()
    expect(body.data?.chain).toBeUndefined()
    expect(body.data?.pay_amount_minor).toBeUndefined()
  })
})

/** 携带当前 access token 的裸 fetch，用于断言网关形状与校验状态码。 */
function rgFetch(path: string, body: unknown, method = 'POST'): Promise<Response> {
  return fetch(`http://api.test/v1${path}`, {
    method,
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${getAccessToken()}`,
    },
    body: JSON.stringify(body),
  })
}

describe('msw responsible 契约（网关 /v1/rg/*）', () => {
  it('status 按币种返回 pending/usage/marketing_blocked/help 的网关形状', async () => {
    const response = await fetch('http://api.test/v1/rg/status?currency=USDT', {
      headers: { Authorization: `Bearer ${getAccessToken()}` },
    })
    const body = await response.json() as { data?: Record<string, unknown> }

    expect(response.status).toBe(200)
    expect(body.data).toMatchObject({
      currency: 'USDT',
      restrictions: [],
      limits: [],
      pending: [],
      marketing_blocked: false,
    })
    expect(body.data?.usage).toMatchObject({
      deposits: expect.any(Number),
      wagers: expect.any(Number),
      net_minor: expect.any(Number),
      loss_minor: expect.any(Number),
      session_seconds: expect.any(Number),
      daily_seconds: expect.any(Number),
    })
    expect(Array.isArray(body.data?.help)).toBe(true)

    const status = await remoteApi.responsible.getStatus('USDT')
    expect(status.currency).toBe('USDT')
    expect(status.marketingBlocked).toBe(false)
    expect(status.usage.sessionSeconds).toBeTypeOf('number')
  })

  it('stats 返回日/周/月三周期并映射为 minor 单位', async () => {
    const stats = await remoteApi.responsible.getStats('CNY')
    for (const period of [stats.day, stats.week, stats.month]) {
      expect(period.depositsMinor).toBeTypeOf('number')
      expect(period.wagersMinor).toBeTypeOf('number')
      expect(period.netMinor).toBeTypeOf('number')
      expect(period.lossMinor).toBeTypeOf('number')
    }
    expect(stats.month.depositsMinor).toBeGreaterThanOrEqual(stats.day.depositsMinor)
  })

  it('限额调低立即生效（pending:false 且省略 change），调高进入 pending 并可撤销', async () => {
    const immediate = await remoteApi.responsible.setLimit({
      currency: 'CNY', kind: 1, period: 1, value: 100_000,
    })
    expect(immediate).toEqual({ pending: false })

    const raised = await remoteApi.responsible.setLimit({
      currency: 'CNY', kind: 1, period: 1, value: 200_000,
    })
    expect(raised.pending).toBe(true)
    expect(raised.change).toMatchObject({ kind: 1, period: 1, value: 200_000 })
    expect(raised.change!.effectiveAtMs).toBeGreaterThan(Date.now())

    const status = await remoteApi.responsible.getStatus('CNY')
    // CNY day deposits seeded at 128_000 minor: a 100_000 limit is over by 28_000,
    // and the negative remaining survives the mock -> wire -> client round trip.
    expect(status.limits).toContainEqual({ kind: 1, period: 1, value: 100_000, remaining: -28_000 })
    expect(status.pending.map((item) => item.id)).toContain(raised.change!.id)

    await remoteApi.responsible.cancelLimitChange(raised.change!.id)
    expect((await remoteApi.responsible.getStatus('CNY')).pending).toEqual([])
  })

  it('限额枚举/取值校验与网关一致：非法 kind、时长越界返回 400 RG_INVALID_REQUEST', async () => {
    const badKind = await rgFetch('/rg/limits', { currency: 'CNY', kind: 9, period: 1, value: 1 })
    expect(badKind.status).toBe(400)
    expect((await badKind.json() as { code?: string }).code).toBe('RG_INVALID_REQUEST')

    const badDuration = await rgFetch('/rg/limits', { currency: 'CNY', kind: 4, period: 4, value: 60 })
    expect(badDuration.status).toBe(400)

    const badPeriod = await rgFetch('/rg/limits', { currency: 'CNY', kind: 1, period: 4, value: 100 })
    expect(badPeriod.status).toBe(400)

    const missingKind = await rgFetch('/rg/limits', { currency: 'CNY', period: 1, value: 100 })
    expect(missingKind.status).toBe(400)
  })

  it('自我排除缺少 confirm 或非法时长返回 422，永久排除 ends_at 为 null', async () => {
    const noConfirm = await rgFetch('/rg/self-exclusion', { duration: 'permanent' })
    expect(noConfirm.status).toBe(422)
    expect((await noConfirm.json() as { code?: string }).code).toBe('RG_INVALID_REQUEST')

    const falseConfirm = await rgFetch('/rg/self-exclusion', { duration: '6m', confirm: false })
    expect(falseConfirm.status).toBe(422)

    const badDuration = await rgFetch('/rg/self-exclusion', { duration: '2y', confirm: true })
    expect(badDuration.status).toBe(422)

    await expect(remoteApi.responsible.startSelfExclusion('permanent')).resolves.toBeUndefined()
    const status = await remoteApi.responsible.getStatus('CNY')
    expect(status.marketingBlocked).toBe(true)
    expect(status.restrictions[0]).toMatchObject({ kind: 2, endsAtMs: null })
  })

  it('自我排除期间限额变更被 RG_RESTRICTION_ACTIVE 拒绝并映射为 i18n key', async () => {
    await remoteApi.responsible.startSelfExclusion('6m')
    await expect(remoteApi.responsible.setLimit({
      currency: 'CNY', kind: 1, period: 1, value: 100,
    })).rejects.toMatchObject({ code: 'RG_RESTRICTION_ACTIVE', status: 409 })

    const response = await rgFetch('/rg/limits', { currency: 'CNY', kind: 1, period: 1, value: 100 })
    expect(response.status).toBe(409)
    expect((await response.json() as { code?: string }).code).toBe('RG_RESTRICTION_ACTIVE')
  })

  it('冷静期非法时长 422；24h 生效后状态可见且可升级为自我排除', async () => {
    const bad = await rgFetch('/rg/cooling-off', { duration: '1h' })
    expect(bad.status).toBe(422)

    await remoteApi.responsible.startCoolingOff('24h')
    const status = await remoteApi.responsible.getStatus()
    expect(status.restrictions.some((item) => item.kind === 1)).toBe(true)
    expect(status.marketingBlocked).toBe(false)

    // 已有冷静期可升级为自我排除；重复冷静期被拒绝。
    const duplicate = await rgFetch('/rg/cooling-off', { duration: '7d' })
    expect(duplicate.status).toBe(409)
    await expect(remoteApi.responsible.startSelfExclusion('1y')).resolves.toBeUndefined()
  })

  it('activity 校验 session_id，返回未确认提醒且 ack 后不再返回', async () => {
    const badSession = await rgFetch('/rg/activity', { session_id: 'bad id!' })
    expect(badSession.status).toBe(400)
    expect((await badSession.json() as { code?: string }).code).toBe('RG_INVALID_REQUEST')

    const emptySession = await rgFetch('/rg/activity', {})
    expect(emptySession.status).toBe(400)

    responsibleMock.seedResponsibleReminders([
      { id: 'rem-1', kind: 'online_time', createdAtMs: Date.now() },
    ])
    const reminders = await remoteApi.responsible.activity('session-1')
    expect(reminders).toEqual([
      { id: 'rem-1', kind: 'online_time', createdAtMs: expect.any(Number) },
    ])

    await remoteApi.responsible.ackReminder('rem-1')
    expect(await remoteApi.responsible.activity('session-1')).toEqual([])
    expect((await remoteApi.responsible.getStatus()).reminders).toEqual([])
  })

  it('心跳累计会话时长，达到阈值产生 online_time 提醒', async () => {
    responsibleMock.seedResponsibleSessionSeconds('session-long', 4 * 60 * 60 - 60)
    const reminders = await remoteApi.responsible.activity('session-long')
    expect(reminders.map((item) => item.kind)).toContain('online_time')
    expect((await remoteApi.responsible.getStatus()).usage.sessionSeconds).toBeGreaterThanOrEqual(4 * 60 * 60)
  })

  it('受保护端点未登录返回 401', async () => {
    clearSession()
    const response = await fetch('http://api.test/v1/rg/status')
    expect(response.status).toBe(401)
    expect((await response.json() as { code?: string }).code).toBe('UNAUTHENTICATED')
  })
})
