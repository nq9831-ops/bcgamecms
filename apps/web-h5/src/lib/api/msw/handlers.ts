// msw handlers：覆盖 api.* 暴露的全部接口（09 号契约），数据源复用 src/lib/api/mock。
// 用于本地离线开发（浏览器 worker）与测试（node server）；生产构建不引入本文件。
import { HttpResponse, http } from 'msw'
import type { AuthResult, BetsFilter, Page } from '../contract'
import type { KycDocumentKind, KycStatusResponse, OrderStatus, TxType } from '../types'
import * as W from '../http/wire'
import * as agentMock from '../mock/agent'
import * as authMock from '../mock/auth'
import * as gameMock from '../mock/game'
import * as kycMock from '../mock/kyc'
import * as lobbyMock from '../mock/lobby'
import * as profileMock from '../mock/profile'
import * as promoMock from '../mock/promo'
import * as recordsMock from '../mock/records'
import * as securityMock from '../mock/security'
import * as walletMock from '../mock/wallet'

/** 匹配任意 host 的 /v1 前缀（dev 走相对路径、测试走 http://api.test）。 */
const endpoint = (path: string) => `*/v1${path}`

const KNOWN_TX_TYPES: readonly TxType[] = ['deposit', 'withdraw', 'bet', 'win', 'bonus', 'commission']
const BET_FILTERS: readonly BetsFilter[] = ['all', 'pending', 'settled', 'void']
const ORDER_STATUSES: readonly OrderStatus[] = [
  'pending',
  'paid',
  'reviewing',
  'approved',
  'paying',
  'success',
  'failed',
  'refunded',
  'rejected',
  'cancelled',
]
const KYC_DOCUMENT_KINDS: readonly KycDocumentKind[] = ['front', 'back', 'selfie']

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
  'wallet.withdraw.error.kycRequired': 'KYC_REQUIRED',
  'auth.error.totpRequired': 'TOTP_REQUIRED',
  'auth.error.invalidCode': 'INVALID_CODE',
  'wallet.withdraw.error.wageringUnfulfilled': 'WAGERING_UNFULFILLED',
  'wallet.withdraw.error.limitExceeded': 'LIMIT_EXCEEDED',
  'wallet.withdraw.error.tooFrequent': 'TOO_FREQUENT',
  'wallet.withdraw.error.riskDenied': 'RISK_DENIED',
  'wallet.withdraw.error.riskReview': 'RISK_REVIEW',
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
  if (result.ok && result.requires2fa) {
    return fail(401, 'TOTP_REQUIRED', 'auth.error.totpRequired')
  }
  if (!result.ok || !result.session) {
    const code = result.message?.includes('invalidCode') ? 'INVALID_CODE' : 'INVALID_CREDENTIALS'
    return fail(code === 'INVALID_CODE' ? 401 : 422, code, result.message ?? 'auth.error.invalidCredentials')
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

function queryOrderStatus(params: URLSearchParams): OrderStatus | undefined {
  const raw = params.get('status')
  return ORDER_STATUSES.find((item) => item === raw)
}

function toWireKycStatus(status: KycStatusResponse): W.WireGatewayKycStatus {
  return {
    status: status.status.toUpperCase() as Uppercase<KycStatusResponse['status']>,
    ...(status.level === undefined ? {} : { level: status.level }),
    ...(status.documentType === undefined ? {} : { document_type: status.documentType }),
    ...(status.documentNumberMasked === undefined
      ? {}
      : { document_number_masked: status.documentNumberMasked }),
    ...(status.name === undefined ? {} : { name: status.name }),
    ...(status.rejectionReason === undefined
      ? {}
      : { rejection_reason: status.rejectionReason }),
    ...(status.updatedAtMs === undefined ? {} : { updated_at: W.toWireTime(status.updatedAtMs) }),
  }
}

async function readBody<T>(request: Request): Promise<T> {
  return (await request.json()) as T
}

function isUploadedFile(value: FormDataEntryValue | null): value is File {
  return (
    typeof value === 'object' &&
    value !== null &&
    'name' in value &&
    typeof value.name === 'string' &&
    'size' in value &&
    typeof value.size === 'number'
  )
}

export const handlers = [
  /* ============ 认证（网关 /v1 实际契约） ============ */
  http.post(endpoint('/auth/login'), async ({ request }) => {
    const body = await readBody<{ username: string; password: string; otp_code?: string }>(request)
    return authResponse(
      await authMock.login({
        login: body.username,
        password: body.password,
        ...(body.otp_code === undefined ? {} : { otpCode: body.otp_code }),
      }),
    )
  }),
  http.post(endpoint('/auth/register'), async ({ request }) => {
    const body = await readBody<{ username: string; password: string }>(request)
    const result = await authMock.register({ login: body.username, password: body.password })
    if (result.ok && result.requires2fa) {
      return authResponse(result)
    }
    if (!result.ok || !result.session) {
      return fail(422, 'INVALID_CREDENTIALS', result.message ?? 'auth.error.invalidCredentials')
    }
    // 网关注册只回 user_id，随后由客户端自动登录。
    return ok({ user_id: result.session.user.id })
  }),
  http.post(endpoint('/auth/logout'), async () => new HttpResponse(null, { status: 204 })),
  http.get(endpoint('/auth/2fa'), async () => ok(W.toWireTwoFaStatus(await securityMock.get2faStatus()))),
  http.post(endpoint('/auth/2fa/enroll'), async () =>
    ok(W.toWireEnroll2fa(await securityMock.enroll2fa())),
  ),
  http.post(endpoint('/auth/2fa/activate'), async ({ request }) => {
    const body = await readBody<{ code: string }>(request)
    try {
      return ok(W.toWireTwoFaStatus(await securityMock.activate2fa(body.code)))
    } catch (error) {
      return fail(401, 'INVALID_CODE', error instanceof Error ? error.message : 'auth.error.invalidCode')
    }
  }),
  http.post(endpoint('/auth/2fa/disable'), async ({ request }) => {
    const body = await readBody<{ code: string }>(request)
    try {
      return ok(W.toWireTwoFaStatus(await securityMock.disable2fa(body.code)))
    } catch (error) {
      return fail(401, 'INVALID_CODE', error instanceof Error ? error.message : 'auth.error.invalidCode')
    }
  }),

  /* ============ KYC（W18 §3.1） ============ */
  http.get(endpoint('/kyc'), async () => ok(toWireKycStatus(await kycMock.getStatus()))),
  http.post(endpoint('/kyc/files'), async ({ request }) => {
    const form = await request.formData()
    const kind = form.get('kind')
    const file = form.get('file')
    if (!KYC_DOCUMENT_KINDS.includes(kind as KycDocumentKind) || !isUploadedFile(file)) {
      return fail(422, 'INVALID_KYC_UPLOAD', 'kyc.error.invalidUpload')
    }
    const uploaded = await kycMock.uploadDocument(kind as KycDocumentKind)
    return ok({ file_id: uploaded.fileId })
  }),
  http.post(endpoint('/kyc'), async ({ request }) => {
    const body = await readBody<{
      level: number
      document_type: 'id_card' | 'passport' | 'driver_license'
      document_number: string
      name: string
      front_file_id: string
      back_file_id: string
      selfie_file_id: string
    }>(request)
    try {
      const status = await kycMock.submit({
        level: body.level,
        documentType: body.document_type,
        documentNumber: body.document_number,
        name: body.name,
        frontFileId: body.front_file_id,
        backFileId: body.back_file_id,
        selfieFileId: body.selfie_file_id,
      })
      return ok(toWireKycStatus(status))
    } catch (error) {
      return fail(422, 'KYC_FILE_REQUIRED', error instanceof Error ? error.message : 'kyc.error.fileRequired')
    }
  }),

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
  http.get(endpoint('/deposits'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const page = await walletMock.listDepositOrders({
      status: queryOrderStatus(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireDepositOrder), pageMeta(page))
  }),
  http.get(endpoint('/deposits/:id'), async ({ params }) => {
    const order = await walletMock.getDepositOrder(String(params.id))
    return order ? ok(W.toWireDepositOrder(order)) : fail(404, 'DEPOSIT_NOT_FOUND', 'deposit not found')
  }),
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
  http.get(endpoint('/payees'), async () =>
    ok((await walletMock.listPayees()).map(W.toWirePayee)),
  ),
  http.post(endpoint('/payees'), async ({ request }) => {
    const body = await readBody<{ name: string; account_no: string; method: 'bank' | 'alipay' | 'wechat' | 'usdt' }>(request)
    const payee = await walletMock.createPayee({
      name: body.name,
      accountNo: body.account_no,
      method: body.method,
    })
    return ok(W.toWirePayee(payee))
  }),
  http.delete(endpoint('/payees/:id'), async ({ params }) => {
    await walletMock.deletePayee(String(params.id))
    return new HttpResponse(null, { status: 204 })
  }),
  http.post(endpoint('/payees/:id/verification'), async ({ params }) => {
    const result = await walletMock.submitPayeeVerification(String(params.id))
    return ok({ verification_id: result.verificationId, status: 1 })
  }),
  http.get(endpoint('/payees/:id/verification'), async ({ params }) => {
    const verification = await walletMock.getPayeeVerification(String(params.id))
    return ok({
      id: verification.id,
      payee_id: verification.payeeId,
      status: verification.status,
      submitted_at: verification.submittedAtMs ? W.toWireTime(verification.submittedAtMs) : undefined,
      reviewed_at: verification.reviewedAtMs ? W.toWireTime(verification.reviewedAtMs) : null,
      reject_code: verification.rejectCode,
    })
  }),
  http.get(endpoint('/withdrawals'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const page = await walletMock.listWithdrawalOrders({
      status: queryOrderStatus(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireWithdrawalOrder), pageMeta(page))
  }),
  http.post(endpoint('/withdrawals'), async ({ request }) => {
    const body = await readBody<{
      payee_id?: string
      currency?: string
      amount_minor: number
      fee_minor?: number
      otp_code?: string
    }>(request)
    const result = await walletMock.submitWithdraw({
      payeeId: body.payee_id,
      amountMinor: body.amount_minor,
      ...(body.otp_code === undefined ? {} : { otpCode: body.otp_code }),
    })
    if (!result.ok || !result.requestId) {
      const code = (result.message && WITHDRAW_ERROR_CODES[result.message]) || 'WITHDRAW_REJECTED'
      return fail(422, code, result.message ?? 'wallet.withdraw.error.submitFailed')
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
      ...(profile.phoneMasked === undefined ? {} : { phone_masked: profile.phoneMasked }),
      ...(profile.emailMasked === undefined ? {} : { email_masked: profile.emailMasked }),
      ...(profile.vip === undefined ? {} : { vip: profile.vip }),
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
