// msw handlers：覆盖 api.* 暴露的全部接口（09 号契约），数据源复用 src/lib/api/mock。
// 用于本地离线开发（浏览器 worker）与测试（node server）；生产构建不引入本文件。
import { HttpResponse, http } from 'msw'
import type { AuthResult, BetsFilter, Page } from '../contract'
import type { TxType } from '../types'
import * as W from '../http/wire'
import * as agentMock from '../mock/agent'
import * as authMock from '../mock/auth'
import * as gameMock from '../mock/game'
import * as lobbyMock from '../mock/lobby'
import * as profileMock from '../mock/profile'
import * as promoMock from '../mock/promo'
import * as recordsMock from '../mock/records'
import * as walletMock from '../mock/wallet'

/** 匹配任意 host 的 /v1 前缀（dev 走相对路径、测试走 http://api.test）。 */
const endpoint = (path: string) => `*/v1${path}`

const KNOWN_TX_TYPES: readonly TxType[] = ['deposit', 'withdraw', 'bet', 'win', 'bonus', 'commission']
const BET_FILTERS: readonly BetsFilter[] = ['all', 'pending', 'settled', 'void']

const BET_ERROR_CODES: Record<string, string> = {
  'bet.error.limit': 'BET_LIMIT_EXCEEDED',
  'game.error.tableLocked': 'TABLE_LOCKED',
  'game.error.tableNotFound': 'TABLE_NOT_FOUND',
  'game.error.stakeOutOfRange': 'STAKE_OUT_OF_RANGE',
}

const DEPOSIT_ERROR_CODES: Record<string, string> = {
  'wallet.error.channelNotFound': 'CHANNEL_NOT_FOUND',
  'wallet.error.amountOutOfRange': 'AMOUNT_OUT_OF_RANGE',
}

const WITHDRAW_ERROR_CODES: Record<string, string> = {
  'wallet.error.methodNotFound': 'METHOD_NOT_FOUND',
  'wallet.error.amountOutOfRange': 'AMOUNT_OUT_OF_RANGE',
  'wallet.error.insufficient': 'INSUFFICIENT_FUNDS',
}

const PROMO_ERROR_CODES: Record<string, string> = {
  'promo.error.notFound': 'PROMO_NOT_FOUND',
  'promo.error.alreadyClaimed': 'ALREADY_CLAIMED',
  'promo.error.expired': 'PROMO_EXPIRED',
  'promo.error.notCompleted': 'PROGRESS_NOT_COMPLETED',
}

function requestId(): string {
  return globalThis.crypto?.randomUUID?.() ?? `req-${Date.now()}`
}

function ok<T>(data: T, meta: Partial<W.WireMeta> = {}) {
  return HttpResponse.json({ data, meta: { request_id: requestId(), ...meta } })
}

function pageMeta(page: Page<unknown>): Partial<W.WireMeta> {
  return { next_cursor: page.nextCursor, has_more: page.hasMore }
}

function fail(status: number, code: string, message: string) {
  return HttpResponse.json(
    { error: { code, message, retryable: status === 429 || status >= 500 }, meta: { request_id: requestId() } },
    { status },
  )
}

function mockFailure(
  status: number,
  message: string | undefined,
  codes: Record<string, string>,
  fallback: string,
) {
  const code = (message && codes[message]) || fallback
  return fail(status, code, message ?? fallback)
}

function authResponse(result: AuthResult) {
  if (!result.ok || !result.session) {
    const code = result.message?.includes('invalidCode') ? 'INVALID_CODE' : 'INVALID_CREDENTIALS'
    return fail(422, code, result.message ?? 'auth.error.invalidCredentials')
  }
  const meta = { server_time: W.toWireTime(Date.now()) }
  return ok(W.toWireSession(result.session), meta)
}

function queryLimit(params: URLSearchParams): number | undefined {
  const raw = params.get('limit')
  if (!raw) return undefined
  const parsed = Number.parseInt(raw, 10)
  return Number.isFinite(parsed) ? parsed : undefined
}

function queryCursor(params: URLSearchParams): string | null {
  return params.get('cursor')
}

function queryType(params: URLSearchParams): TxType | undefined {
  const raw = params.get('type')?.toLowerCase()
  return KNOWN_TX_TYPES.find((item) => item === raw)
}

function queryBetFilter(params: URLSearchParams): BetsFilter {
  const raw = params.get('status')
  return BET_FILTERS.find((item) => item === raw) ?? 'all'
}

function queryFromMs(params: URLSearchParams): number | undefined {
  const raw = params.get('created_from')
  if (!raw) return undefined
  const parsed = Date.parse(raw)
  return Number.isFinite(parsed) ? parsed : undefined
}

async function readBody<T>(request: Request): Promise<T> {
  return (await request.json()) as T
}

export const handlers = [
  /* ============ 认证（网关 /v1 实际契约） ============ */
  http.post(endpoint('/auth/login'), async ({ request }) => {
    const body = await readBody<{ username: string; password: string }>(request)
    // 网关不区分 2FA，msw 只验证空账号密码。
    return authResponse(
      await authMock.login({ login: body.username, password: body.password, otpCode: '000000' }),
    )
  }),
  http.post(endpoint('/auth/register'), async ({ request }) => {
    const body = await readBody<{ username: string; password: string }>(request)
    const result = await authMock.register({ login: body.username, password: body.password })
    if (!result.ok || !result.session) {
      return fail(422, 'INVALID_CREDENTIALS', result.message ?? 'auth.error.invalidCredentials')
    }
    // 网关注册只回 user_id，随后由客户端自动登录。
    return ok({ user_id: result.session.user.id })
  }),
  http.post(endpoint('/auth/logout'), async () => new HttpResponse(null, { status: 204 })),

  /* ============ 大厅（09 §2.4） ============ */
  http.get(endpoint('/banners'), async () => ok((await lobbyMock.getBanners()).map(W.toWireBanner))),
  http.get(endpoint('/categories'), async () =>
    ok((await lobbyMock.listCategories()).map(W.toWireCategory)),
  ),
  http.get(endpoint('/games/recent'), async () =>
    ok((await lobbyMock.listRecentGames()).map(W.toWireGame)),
  ),
  http.get(endpoint('/games'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const search = params.get('search')
    const games = search
      ? await lobbyMock.searchGames(search)
      : await lobbyMock.listGames({ categoryId: params.get('category_id') ?? undefined })
    return ok(games.map(W.toWireGame))
  }),
  http.get(endpoint('/games/:id'), async ({ params }) => {
    const game = await gameMock.getGame(String(params.id))
    return game ? ok(W.toWireGame(game)) : fail(404, 'GAME_NOT_FOUND', 'game not found')
  }),

  /* ============ 桌台 / 注单（09 §2.5） ============ */
  http.get(endpoint('/tables/:id'), async ({ params }) => {
    const table = await gameMock.getTable(String(params.id))
    return table ? ok(W.toWireTable(table)) : fail(404, 'TABLE_NOT_FOUND', 'table not found')
  }),
  http.get(endpoint('/bets'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const page = await recordsMock.listBets({
      status: queryBetFilter(params),
      fromMs: queryFromMs(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireBet), pageMeta(page))
  }),
  http.post(endpoint('/bets'), async ({ request }) => {
    const body = await readBody<{
      table_id: string
      round_id: string
      currency: 'CNY' | 'USDT' | 'BTC'
      selection: Parameters<typeof gameMock.placeBet>[0]['market']
      amount_minor: number
      odds?: string
      game_id?: string
    }>(request)
    const result = await gameMock.placeBet({
      tableId: body.table_id,
      roundId: body.round_id,
      market: body.selection,
      stakeMinor: body.amount_minor,
      currency: body.currency,
      odds: body.odds,
      gameId: body.game_id,
      idempotencyKey: request.headers.get('Idempotency-Key') ?? crypto.randomUUID(),
    })
    if (!result.ok || !result.betId) {
      return mockFailure(422, result.message, BET_ERROR_CODES, 'BET_REJECTED')
    }
    return ok(
      {
        bet_id: result.betId,
        status: 'ACCEPTED',
        status_text: 'ACCEPTED',
        total_stake: { amount_minor: body.amount_minor, currency: body.currency },
      },
      { server_time: W.toWireTime(Date.now()) },
    )
  }),
  http.get(endpoint('/bets/:id'), async ({ params }) => {
    const bet = await recordsMock.getBet(String(params.id))
    return bet ? ok(W.toWireBet(bet)) : fail(404, 'BET_NOT_FOUND', 'bet not found')
  }),

  /* ============ 钱包 / 充值 / 提现（网关 /v1 实际契约） ============ */
  http.get(endpoint('/wallets'), async () => {
    const summary = await walletMock.getSummary()
    return ok({
      wallets: [
        {
          currency: summary.currency,
          scale: 2,
          available_minor: summary.availableMinor,
          frozen_minor: summary.lockedMinor,
          pending_minor: summary.pendingMinor,
          bonus_locked_minor: summary.bonusMinor,
        },
      ],
    })
  }),
  http.get(endpoint('/wallets/:id/transactions'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const page = await walletMock.listTransactions({
      type: queryType(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireTx), pageMeta(page))
  }),
  http.get(endpoint('/payment/channels'), async () =>
    ok((await walletMock.listDepositChannels()).map(W.toWireDepositChannel)),
  ),
  http.get(endpoint('/payment/withdraw-methods'), async () =>
    ok((await walletMock.listWithdrawMethods()).map(W.toWireWithdrawMethod)),
  ),
  http.post(endpoint('/deposits'), async ({ request }) => {
    const body = await readBody<{ channel_id: string; currency?: string; amount_minor: number }>(request)
    const result = await walletMock.createDepositOrder({
      channelId: body.channel_id,
      amountMinor: body.amount_minor,
    })
    if (!result.ok || !result.orderId) {
      return mockFailure(422, result.message, DEPOSIT_ERROR_CODES, 'DEPOSIT_REJECTED')
    }
    return ok({
      order_id: result.orderId,
      status: 'PENDING',
      status_text: 'PENDING',
      amount_minor: body.amount_minor,
      currency: body.currency ?? 'CNY',
    })
  }),
  http.post(endpoint('/withdrawals'), async ({ request }) => {
    const body = await readBody<{
      payee_id: string
      currency?: string
      amount_minor: number
      fee_minor?: number
    }>(request)
    // 网关按 payee_id 出款；msw 复用 mock 的提现方式 id 作为 payee_id。
    const result = await walletMock.submitWithdraw({
      methodId: body.payee_id,
      amountMinor: body.amount_minor,
    })
    if (!result.ok || !result.requestId) {
      return mockFailure(422, result.message, WITHDRAW_ERROR_CODES, 'WITHDRAW_REJECTED')
    }
    return ok({
      order_id: result.requestId,
      status: 'PENDING',
      status_text: 'PENDING',
      amount_minor: body.amount_minor,
      fee_minor: body.fee_minor ?? 0,
      currency: body.currency ?? 'CNY',
    })
  }),

  /* ============ 活动（09 §2.6） ============ */
  http.get(endpoint('/promotions'), async () => ok((await promoMock.listPromos()).map(W.toWirePromo))),
  http.post(endpoint('/promotions/:id/claim'), async ({ params }) => {
    const result = await promoMock.claimPromo(String(params.id))
    if (!result.ok) return mockFailure(422, result.message, PROMO_ERROR_CODES, 'PROMO_REJECTED')
    return ok({ claimed: true })
  }),

  /* ============ 账户 / 代理（09 §2.2、§2.7） ============ */
  http.get(endpoint('/me'), async () => {
    const profile = await profileMock.getProfile()
    return ok({
      id: profile.userId,
      tenant_id: 't1',
      username: profile.nickname,
      status: 1,
      kyc_level: profile.kycStatus === 'verified' ? 2 : profile.kycStatus === 'pending' ? 1 : 0,
      vip_level: profile.level,
      locale: 'zh-CN',
      currency: profile.currency,
      registered_at: W.toWireTime(profile.createdAtMs),
    })
  }),
  http.get(endpoint('/agent/summary'), async () =>
    ok(W.toWireAgentSummary(await agentMock.getSummary())),
  ),
  http.get(endpoint('/agent/subordinates'), async () =>
    ok((await agentMock.listDownlines()).map(W.toWireDownline)),
  ),
  http.get(endpoint('/agent/commissions'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const days = Number.parseInt(params.get('days') ?? '', 10)
    return ok(
      (await agentMock.listReport(Number.isFinite(days) ? { days } : {})).map(W.toWireAgentReport),
    )
  }),
]
