// @vitest-environment node
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { remoteApi } from '../http/endpoints'
import { clearSession, getAccessToken } from '../http/token'
import * as authMock from '../mock/auth'
import * as kycMock from '../mock/kyc'
import * as promoMock from '../mock/promo'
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
})
