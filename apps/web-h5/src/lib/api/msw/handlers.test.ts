import { afterAll, afterEach, beforeAll, describe, expect, it } from 'vitest'
import { remoteApi } from '../http/endpoints'
import { getAccessToken, setAccessToken } from '../http/token'
import { resetPlacedBets } from '../mock/records'
import { server } from './server'

// msw 冒烟：远程 API 客户端 ↔ handler ↔ 既有 mock 数据全链路。
// onUnhandledFrame=error 保证 api.* 暴露的接口都有 handler（新增接口未 mock 会立刻失败）。
beforeAll(() => server.listen({ onUnhandledFrame: 'error' }))
afterEach(() => {
  server.resetHandlers()
  resetPlacedBets()
  setAccessToken(null)
})
afterAll(() => server.close())

describe('msw handlers 冒烟', () => {
  it('登录（网关 username 契约）签发 token 并落本地', async () => {
    const signed = await remoteApi.auth.login({ login: 'demo', password: 'secret' })
    expect(signed.ok).toBe(true)
    expect(signed.session?.requires2fa).toBe(false)
    expect(signed.session?.user.nickname).toBe('demo')
    expect(getAccessToken()).toBe(signed.session?.accessToken)
  })

  it('注册后自动登录换取会话', async () => {
    const registered = await remoteApi.auth.register({ login: 'newbie', password: 'pw-123456' })
    expect(registered.ok).toBe(true)
    expect(registered.session?.accessToken).toBeTruthy()
    expect(getAccessToken()).toBe(registered.session?.accessToken)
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
      gameId: 'game-baccarat',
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
      gameId: 'game-baccarat',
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

    const withdraw = await remoteApi.wallet.submitWithdraw({
      methodId: 'wm-alipay',
      amountMinor: 10_000,
    })
    expect(withdraw).toMatchObject({ ok: true, requestId: 'WDR-20261128-0001' })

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
})
