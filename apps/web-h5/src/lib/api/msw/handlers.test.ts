// @vitest-environment node
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { remoteApi } from '../http/endpoints'
import { getAccessToken, setAccessToken } from '../http/token'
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
beforeEach(() => walletMock.resetWallet())
afterEach(() => {
  server.resetHandlers()
  resetPlacedBets()
  authMock.resetAuth()
  kycMock.resetKyc()
  walletMock.resetWallet()
  promoMock.resetPromos()
  setAccessToken(null)
})
afterAll(() => server.close())

describe('msw handlers 冒烟', () => {
  it('未覆盖 API 请求仍触发 onUnhandledFrame=error', async () => {
    await expect(fetch('http://api.test/v1/not-implemented')).rejects.toThrow()
  })

  it('登录（网关 username 契约）签发 token 并落本地', async () => {
    const signed = await remoteApi.auth.login({ login: 'demo', password: 'secret' })
    expect(signed.ok).toBe(true)
    expect(signed.session?.requires2fa).toBe(false)
    expect(signed.session?.user.nickname).toBe('demo')
    expect(getAccessToken()).toBe(signed.session?.accessToken)
  })

  it('注册重复用户名返回 USERNAME_TAKEN 且不签发会话', async () => {
    const result = await remoteApi.auth.register({ login: 'demo', password: 'pw-123456' })
    expect(result).toEqual({ ok: false, message: 'auth.error.usernameTaken' })
    expect(getAccessToken()).toBeNull()
  })

  it('注册后自动登录换取会话', async () => {
    const registered = await remoteApi.auth.register({ login: 'newbie', password: 'pw-123456' })
    expect(registered.ok).toBe(true)
    expect(registered.session?.accessToken).toBeTruthy()
    expect(getAccessToken()).toBe(registered.session?.accessToken)
  })

  it('2FA 已启用时注册成功但自动登录返回 OTP 挑战', async () => {
    securityMock.seedTwoFaEnabled(true)

    const response = await fetch('http://api.test/v1/auth/register', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username: 'newbie-2fa', password: 'pw-123456' }),
    })
    expect(response.status).toBe(401)
    expect(await response.json()).toMatchObject({ error: { code: 'TOTP_REQUIRED' } })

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

    const payee = (await remoteApi.wallet.listPayees()).find((item) => item.verified)!
    expect(payee).toBeDefined()
    const withdraw = await remoteApi.wallet.submitWithdraw({
      payeeId: payee.id,
      amountMinor: 20_000,
    })
    expect(withdraw).toMatchObject({ ok: true, requestId: 'WDR-20261128-0001', feeMinor: 200 })
    const withdrawalOrders = await remoteApi.wallet.listWithdrawalOrders({ status: 'pending' })
    expect(withdrawalOrders.items).toEqual([
      expect.objectContaining({
        id: withdraw.requestId,
        payeeId: payee.id,
        amountMinor: 20_000,
        status: 'pending',
      }),
    ])

    const claimed = await remoteApi.promo.claimPromo('p-weekend-rebate')
    expect(claimed).toMatchObject({ ok: false, message: 'promo.error.alreadyClaimed' })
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

  it('默认 KYC 状态与个人中心一致且为已验证', async () => {
    expect(await remoteApi.kyc.getStatus()).toMatchObject({ status: 'verified' })
    expect(await remoteApi.profile.getProfile()).toMatchObject({ kycStatus: 'verified' })
  })

  it('KYC multipart 上传三类文件后提交为 pending', async () => {
    kycMock.seedKycStatus({ status: 'none' })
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
    expect(listed).toContainEqual(created)

    await remoteApi.wallet.deletePayee(created.id)
    expect(await remoteApi.wallet.listPayees()).toEqual([expect.objectContaining({ id: 'PAYEE-SEED-001' })])
  })

  it.each([
    'KYC_REQUIRED',
    'TOTP_REQUIRED',
    'WAGERING_UNFULFILLED',
    'LIMIT_EXCEEDED',
    'TOO_FREQUENT',
    'RISK_DENIED',
    'RISK_REVIEW',
  ] as const)('提现合规失败 %s 返回状态 422 和稳定错误码', async (code) => {
    const payee = (await remoteApi.wallet.listPayees()).find((item) => item.verified)!
    walletMock.seedWithdrawalComplianceFailure(code)

    const response = await fetch('http://api.test/v1/withdrawals', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        payee_id: payee.id,
        currency: 'CNY',
        amount_minor: 10_000,
        fee_minor: 0,
      }),
    })
    const body = (await response.json()) as { error?: { code?: string } }

    expect(response.status).toBe(422)
    expect(body.error?.code).toBe(code)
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

  it('未验证收款账户提现返回 PAYEE_NOT_VERIFIED 并由 remoteApi 映射', async () => {
    const payee = await remoteApi.wallet.createPayee({
      name: 'Unverified Payee',
      accountNo: 'TQn9Y2khEsLJW1ChVWFMSMeRDow5KcbLSE',
      method: 'usdt',
    })

    const response = await fetch('http://api.test/v1/withdrawals', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ payee_id: payee.id, currency: 'CNY', amount_minor: 10_000, fee_minor: 0 }),
    })
    expect(response.status).toBe(422)
    expect(await response.json()).toMatchObject({ error: { code: 'PAYEE_NOT_VERIFIED' } })
    await expect(remoteApi.wallet.submitWithdraw({ payeeId: payee.id, amountMinor: 10_000 })).resolves.toEqual({
      ok: false,
      message: 'wallet.withdraw.error.payeeNotVerified',
    })
  })

  it('微信未验证收款账户不能提现', async () => {
    const payee = await remoteApi.wallet.createPayee({
      name: 'WeChat Payee',
      accountNo: 'wxpay-alice',
      method: 'wechat',
    })

    const result = await remoteApi.wallet.submitWithdraw({ payeeId: payee.id, amountMinor: 10_000 })

    expect(result).toEqual({ ok: false, message: 'wallet.withdraw.error.payeeNotVerified' })
    expect((await remoteApi.wallet.listWithdrawalOrders({ status: 'pending' })).items).toEqual([])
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
