// msw handlers：覆盖 api.* 暴露的全部接口（09 号契约），数据源复用 src/lib/api/mock。
// 用于本地离线开发（浏览器 worker）与测试（node server）；生产构建不引入本文件。
import { HttpResponse, http } from 'msw'
import type { AuthResult, AuthSession, BetsFilter, Page } from '../contract'
import type {
  CoolingOffDuration,
  KycDocumentKind,
  KycStatusResponse,
  OrderStatus,
  SelfExclusionDuration,
  TxType,
} from '../types'
import { ApiError } from '../http/errors'
import * as W from '../http/wire'
import * as agentMock from '../mock/agent'
import * as authMock from '../mock/auth'
import * as gameMock from '../mock/game'
import * as kycMock from '../mock/kyc'
import * as lobbyMock from '../mock/lobby'
import * as profileMock from '../mock/profile'
import * as promoMock from '../mock/promo'
import * as recordsMock from '../mock/records'
import * as responsibleMock from '../mock/responsible'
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

function ok<T>(data: T, meta: Partial<W.WireMeta> = {}, status = 200) {
  return HttpResponse.json({
    data,
    meta: { request_id: requestId(), server_time: W.toWireTime(Date.now()), ...meta },
  }, { status })
}

function pageMeta(page: Page<unknown>): Partial<W.WireMeta> {
  return { next_cursor: page.nextCursor, has_more: page.hasMore }
}

function fail(status: number, code: string, message: string) {
  return HttpResponse.json(
    { code, message, request_id: requestId() },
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

const accessTokens = new Set<string>()
const refreshTokens = new Map<string, AuthSession>()
const refreshByAccess = new Map<string, string>()
const familyByToken = new Map<string, string>()
const rotatedRefreshFamilies = new Map<string, string>()
const tokenFamilies = new Map<string, { access: Set<string>; refresh: Set<string> }>()

function issueTokenPair(session: AuthSession, familyID: string = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random()}`) {
  const suffix = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random()}`
  const accessToken = `mock-access-${suffix}`
  const refreshToken = `mock-refresh-${suffix}`
  const issued = { ...session, accessToken, refreshToken }
  const family = tokenFamilies.get(familyID) ?? { access: new Set<string>(), refresh: new Set<string>() }
  family.access.add(accessToken)
  family.refresh.add(refreshToken)
  tokenFamilies.set(familyID, family)
  familyByToken.set(accessToken, familyID)
  familyByToken.set(refreshToken, familyID)
  accessTokens.add(accessToken)
  refreshTokens.set(refreshToken, issued)
  refreshByAccess.set(accessToken, refreshToken)
  return {
    access_token: accessToken,
    refresh_token: refreshToken,
    token_type: 'Bearer',
    expires_in: session.expiresInSec,
    user_id: session.user.id,
  }
}

function requireAuth(request: Request) {
  const authorization = request.headers.get('Authorization')
  const token = authorization?.startsWith('Bearer ') ? authorization.slice(7) : ''
  return token.length > 0 && accessTokens.has(token)
}

function authResponse(result: AuthResult, status = 200) {
  if (result.ok && result.requires2fa) {
    return fail(401, 'TOTP_REQUIRED', 'auth.error.totpRequired')
  }
  if (!result.ok || !result.session) {
    const code = result.message?.includes('invalidCode') ? 'INVALID_CODE' : 'INVALID_CREDENTIALS'
    return fail(code === 'INVALID_CODE' ? 401 : 422, code, result.message ?? 'auth.error.invalidCredentials')
  }
  return ok(issueTokenPair(result.session), {}, status)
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

/* ============ 负责任博彩校验辅助（对齐网关 handlers_responsible.go） ============ */

const COOLING_DURATIONS: readonly string[] = ['24h', '7d', '30d']
const SELF_EXCLUSION_DURATIONS: readonly string[] = ['6m', '1y', 'permanent']

/** mock 以 ApiError(RG_*) 抛出；handler 原样回传状态码与错误码。 */
function rgFailure(error: unknown) {
  if (ApiError.is(error)) return fail(error.status, error.code, error.message)
  return fail(500, 'INTERNAL', 'internal error')
}

/** session_id：非空、≤64 字节、字符集 [A-Za-z0-9_-]。 */
function validRGSessionID(value: unknown): value is string {
  return typeof value === 'string' && value.length > 0 && value.length <= 64 && /^[A-Za-z0-9_-]+$/.test(value)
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
    return authResponse(await authMock.register({ login: body.username, password: body.password }), 201)
  }),
  http.post(endpoint('/auth/refresh'), async ({ request }) => {
    const body = await readBody<{ refresh_token?: string }>(request)
    const session = body.refresh_token ? refreshTokens.get(body.refresh_token) : undefined
    if (!session || !body.refresh_token) {
      return fail(401, body.refresh_token ? 'REFRESH_REUSED' : 'INVALID_REFRESH', 'refresh token is invalid or reused')
    }
    const familyID = familyByToken.get(body.refresh_token)
    refreshTokens.delete(body.refresh_token)
    accessTokens.delete(session.accessToken)
    refreshByAccess.delete(session.accessToken)
    familyByToken.delete(body.refresh_token)
    familyByToken.delete(session.accessToken)
    if (familyID) rotatedRefreshFamilies.set(body.refresh_token, familyID)
    if (familyID) {
      tokenFamilies.get(familyID)?.refresh.delete(body.refresh_token)
      tokenFamilies.get(familyID)?.access.delete(session.accessToken)
    }
    return ok(issueTokenPair(session, familyID))
  }),
  http.post(endpoint('/auth/logout'), async ({ request }) => {
    const body = await request.json().catch(() => ({})) as { refresh_token?: string }
    const authorization = request.headers.get('Authorization')
    const accessToken = authorization?.startsWith('Bearer ') ? authorization.slice(7) : ''
    const refreshToken = body.refresh_token ?? refreshByAccess.get(accessToken)
    const familyID = (refreshToken ? familyByToken.get(refreshToken) : undefined)
      ?? (refreshToken ? rotatedRefreshFamilies.get(refreshToken) : undefined)
      ?? familyByToken.get(accessToken)
    if (familyID) {
      const family = tokenFamilies.get(familyID)
      for (const token of family?.access ?? []) {
        accessTokens.delete(token)
        refreshByAccess.delete(token)
        familyByToken.delete(token)
      }
      for (const token of family?.refresh ?? []) {
        refreshTokens.delete(token)
        familyByToken.delete(token)
        rotatedRefreshFamilies.delete(token)
      }
      tokenFamilies.delete(familyID)
    }
    accessTokens.delete(accessToken)
    refreshByAccess.delete(accessToken)
    familyByToken.delete(accessToken)
    if (refreshToken) {
      refreshTokens.delete(refreshToken)
      familyByToken.delete(refreshToken)
      rotatedRefreshFamilies.delete(refreshToken)
    }
    return new HttpResponse(null, { status: 204 })
  }),
  http.get(endpoint('/auth/2fa'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok(W.toWireTwoFaStatus(await securityMock.get2faStatus()))
  }),
  http.post(endpoint('/auth/2fa/enroll'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok(W.toWireEnroll2fa(await securityMock.enroll2fa()))
  }),
  http.post(endpoint('/auth/2fa/activate'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ code: string }>(request)
    try {
      return ok(W.toWireTwoFaStatus(await securityMock.activate2fa(body.code)))
    } catch (error) {
      return fail(401, 'INVALID_CODE', error instanceof Error ? error.message : 'auth.error.invalidCode')
    }
  }),
  http.post(endpoint('/auth/2fa/disable'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ code: string }>(request)
    try {
      return ok(W.toWireTwoFaStatus(await securityMock.disable2fa(body.code)))
    } catch (error) {
      return fail(401, 'INVALID_CODE', error instanceof Error ? error.message : 'auth.error.invalidCode')
    }
  }),

  /* ============ KYC（W18 §3.1） ============ */
  http.get(endpoint('/kyc'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok(toWireKycStatus(await kycMock.getStatus()))
  }),
  http.post(endpoint('/kyc/files'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
  http.get(endpoint('/content/home.banner'), async () =>
    ok((await lobbyMock.getCmsBanners()).map(W.toWireDeliveryItem)),
  ),
  http.get(endpoint('/categories'), async () =>
    ok((await lobbyMock.listCategories()).map(W.toWireCategory)),
  ),
  http.get(endpoint('/games/recent'), async () =>
    ok((await lobbyMock.listRecentGames()).map(W.toWireGame)),
  ),
  http.get(endpoint('/games'), async ({ request }) => {
    const params = new URL(request.url).searchParams
    const page = await lobbyMock.listGamePage({
      categoryId: params.get('category_id') ?? undefined,
      search: params.get('search') ?? undefined,
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireGame), pageMeta(page))
  }),
  http.get(endpoint('/games/:id'), async ({ params }) => {
    const game = await gameMock.getGame(String(params.id))
    return game ? ok(W.toWireGame(game)) : fail(404, 'GAME_NOT_FOUND', 'game not found')
  }),

  /* ============ 桌台 / 注单（09 §2.5） ============ */
  http.get(endpoint('/tables/:id'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const table = await gameMock.getTable(String(params.id))
    return table ? ok(W.toWireTable(table)) : fail(404, 'TABLE_NOT_FOUND', 'table not found')
  }),
  http.get(endpoint('/bets'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
  http.get(endpoint('/bets/:id'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const bet = await recordsMock.getBet(String(params.id))
    return bet ? ok(W.toWireBet(bet)) : fail(404, 'BET_NOT_FOUND', 'bet not found')
  }),

  /* ============ 钱包 / 充值 / 提现（网关 /v1 实际契约） ============ */
  http.get(endpoint('/wallets'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
          wagering_required_minor: summary.wagerRequiredMinor,
          wagering_accrued_minor: summary.wagerDoneMinor,
        },
      ],
    })
  }),
  http.get(endpoint('/wallets/:id/transactions'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const page = await walletMock.listTransactions({
      type: queryType(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireTx), pageMeta(page))
  }),
  http.get(endpoint('/payment/channels'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok((await walletMock.listDepositChannels()).map(W.toWireDepositChannel))
  }),
  http.get(endpoint('/payment/withdraw-methods'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok((await walletMock.listWithdrawMethods()).map(W.toWireWithdrawMethod))
  }),
  http.get(endpoint('/deposits'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const page = await walletMock.listDepositOrders({
      status: queryOrderStatus(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireDepositOrder), pageMeta(page))
  }),
  http.get(endpoint('/deposits/:id'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const order = await walletMock.getDepositOrder(String(params.id))
    return order ? ok(W.toWireDepositOrder(order)) : fail(404, 'DEPOSIT_NOT_FOUND', 'deposit not found')
  }),
  http.post(endpoint('/deposits'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ channel_id: string; currency?: string; amount_minor: number }>(request)
    // 链上自收款：未就绪时网关拒发地址并返回 503，不落单。
    if (
      body.channel_id === walletMock.TRC20_COLLECTION_CHANNEL_ID &&
      !walletMock.getTrc20CollectionAddress()
    ) {
      return fail(503, 'CHAIN_COLLECTION_UNAVAILABLE', 'On-chain collection is unavailable')
    }
    const result = await walletMock.createDepositOrder({
      channelId: body.channel_id,
      amountMinor: body.amount_minor,
    })
    if (!result.ok || !result.orderId) {
      if (result.message === 'wallet.deposit.error.chainUnavailable') {
        return fail(503, 'CHAIN_COLLECTION_UNAVAILABLE', 'On-chain collection is unavailable')
      }
      return mockFailure(422, result.message, DEPOSIT_ERROR_CODES, 'DEPOSIT_REJECTED')
    }
    if (result.payAddress !== undefined) {
      // 与网关 handlers_money.go 链上分支一致：新建恒为 PENDING（含 status_text），
      // 带收款三字段；重放已结算订单时网关输出真实状态并省略收款字段。
      return ok({
        order_id: result.orderId,
        status: 'PENDING',
        status_text: 'PENDING',
        amount_minor: body.amount_minor,
        currency: result.currency ?? body.currency ?? 'USDT',
        chain: result.chain,
        pay_address: result.payAddress,
        pay_amount_minor: result.payAmountMinor,
      })
    }
    return ok({
      order_id: result.orderId,
      status: 'PENDING',
      status_text: 'PENDING',
      amount_minor: body.amount_minor,
      currency: result.currency ?? body.currency ?? 'CNY',
    })
  }),
  http.get(endpoint('/payees'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok((await walletMock.listPayees()).map(W.toWirePayee))
  }),
  http.post(endpoint('/payees'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ name: string; account_no: string; method: 'bank' | 'alipay' | 'wechat' | 'usdt' }>(request)
    const payee = await walletMock.createPayee({
      name: body.name,
      accountNo: body.account_no,
      method: body.method,
    })
    return ok(W.toWirePayee(payee))
  }),
  http.delete(endpoint('/payees/:id'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    await walletMock.deletePayee(String(params.id))
    return new HttpResponse(null, { status: 204 })
  }),
  http.post(endpoint('/payees/:id/verification'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const result = await walletMock.submitPayeeVerification(String(params.id))
    return ok({ verification_id: result.verificationId, status: 1 })
  }),
  http.get(endpoint('/payees/:id/verification'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const page = await walletMock.listWithdrawalOrders({
      status: queryOrderStatus(params),
      cursor: queryCursor(params),
      limit: queryLimit(params),
    })
    return ok(page.items.map(W.toWireWithdrawalOrder), pageMeta(page))
  }),
  http.post(endpoint('/withdrawals'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{
      payee_id?: string
      method_id?: string
      currency?: string
      amount_minor: number
      otp_code?: string
    }>(request)
    const method = body.method_id
      ? (await walletMock.listWithdrawMethods()).find((item) => item.id === body.method_id)
      : undefined
    const payee = body.payee_id
      ? (await walletMock.listPayees()).find((item) => item.id === body.payee_id)
      : undefined
    if (!method || (body.payee_id && (!payee || payee.method !== method.method))) {
      return fail(422, 'METHOD_NOT_FOUND', 'withdrawal method is unavailable')
    }
    const result = await walletMock.submitWithdraw({
      payeeId: body.payee_id,
      methodId: method.id,
      amountMinor: body.amount_minor,
      ...(body.otp_code === undefined ? {} : { otpCode: body.otp_code }),
    })
    if (!result.ok || !result.requestId) {
      const code = (result.message && WITHDRAW_ERROR_CODES[result.message]) || 'WITHDRAW_REJECTED'
      const status = code === 'TOO_FREQUENT' ? 429 : code === 'RISK_DENIED' || code === 'RISK_REVIEW' ? 403 : 422
      return fail(status, code, result.message ?? 'wallet.withdraw.error.submitFailed')
    }
    return ok({
      order_id: result.requestId,
      status: 'PENDING',
      status_text: 'PENDING',
      amount_minor: body.amount_minor,
      fee_minor: method.feeMinor,
      currency: method.currency,
    }, {}, 201)
  }),

  /* ============ 活动（09 §2.6） ============ */
  http.get(endpoint('/promotions'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok((await promoMock.listPromos()).map(W.toWirePromo))
  }),
  http.post(endpoint('/promotions/:id/claim'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const result = await promoMock.claimPromo(String(params.id))
    if (!result.ok) return mockFailure(422, result.message, PROMO_ERROR_CODES, 'PROMO_REJECTED')
    return ok({ claimed: true })
  }),

  /* ============ 账户 / 代理（09 §2.2、§2.7） ============ */
  http.get(endpoint('/me'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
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
  http.get(endpoint('/agent/summary'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok(W.toWireAgentSummary(await agentMock.getSummary()))
  }),
  http.get(endpoint('/agent/subordinates'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    return ok((await agentMock.listDownlines()).map(W.toWireDownline))
  }),
  http.get(endpoint('/agent/commissions'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const days = Number.parseInt(params.get('days') ?? '', 10)
    return ok(
      (await agentMock.listReport(Number.isFinite(days) ? { days } : {})).map(W.toWireAgentReport),
    )
  }),

  /* ============ 负责任博彩（网关 /v1/rg/*，CMP-020~028） ============ */
  http.get(endpoint('/rg/status'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const status = await responsibleMock.getStatus(params.get('currency') ?? undefined)
    return ok(W.toWireResponsibleStatus(status))
  }),
  http.get(endpoint('/rg/stats'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const params = new URL(request.url).searchParams
    const stats = await responsibleMock.getStats(params.get('currency') ?? undefined)
    return ok(W.toWireResponsibleStats(stats))
  }),
  http.post(endpoint('/rg/limits'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{
      currency?: string
      kind?: number
      period?: number
      value?: number | null
    }>(request)
    const kind = Number(body.kind)
    const period = Number(body.period)
    if (!Number.isInteger(kind) || kind === 0 || !Number.isInteger(period) || period === 0) {
      return fail(400, 'RG_INVALID_REQUEST', 'kind and period are required')
    }
    try {
      const result = await responsibleMock.setLimit({
        currency: body.currency ?? 'CNY',
        kind: kind as Parameters<typeof responsibleMock.setLimit>[0]['kind'],
        period: period as Parameters<typeof responsibleMock.setLimit>[0]['period'],
        value: body.value ?? null,
      })
      return ok(W.toWireSetLimitResult(result), {}, 201)
    } catch (error) {
      return rgFailure(error)
    }
  }),
  http.delete(endpoint('/rg/limits/changes/:id'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    try {
      await responsibleMock.cancelLimitChange(String(params.id))
      return new HttpResponse(null, { status: 204 })
    } catch (error) {
      return rgFailure(error)
    }
  }),
  http.post(endpoint('/rg/cooling-off'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ duration?: string }>(request)
    const duration = String(body.duration ?? '').trim()
    if (!COOLING_DURATIONS.includes(duration)) {
      return fail(422, 'RG_INVALID_REQUEST', 'duration must be one of 24h, 7d, 30d')
    }
    try {
      const restriction = await responsibleMock.startCoolingOff(duration as CoolingOffDuration)
      return ok(W.toWireResponsibleRestriction(restriction), {}, 201)
    } catch (error) {
      return rgFailure(error)
    }
  }),
  http.post(endpoint('/rg/self-exclusion'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ duration?: string; confirm?: boolean }>(request)
    const duration = String(body.duration ?? '').trim()
    if (!SELF_EXCLUSION_DURATIONS.includes(duration)) {
      return fail(422, 'RG_INVALID_REQUEST', 'duration must be one of 6m, 1y, permanent')
    }
    if (body.confirm !== true) {
      return fail(422, 'RG_INVALID_REQUEST', 'confirm must be true to start self-exclusion')
    }
    try {
      const restriction = await responsibleMock.startSelfExclusion(duration as SelfExclusionDuration)
      return ok(W.toWireResponsibleRestriction(restriction), {}, 201)
    } catch (error) {
      return rgFailure(error)
    }
  }),
  http.post(endpoint('/rg/activity'), async ({ request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    const body = await readBody<{ session_id?: string }>(request)
    if (!validRGSessionID(body.session_id)) {
      return fail(400, 'RG_INVALID_REQUEST', 'session_id is required, at most 64 characters of [A-Za-z0-9_-]')
    }
    try {
      const reminders = await responsibleMock.activity(body.session_id)
      return ok({ reminders: reminders.map(W.toWireResponsibleReminder) })
    } catch (error) {
      return rgFailure(error)
    }
  }),
  http.post(endpoint('/rg/reminders/:id/ack'), async ({ params, request }) => {
    if (!requireAuth(request)) return fail(401, 'UNAUTHENTICATED', 'authentication required')
    try {
      await responsibleMock.ackReminder(String(params.id))
      return new HttpResponse(null, { status: 204 })
    } catch (error) {
      return rgFailure(error)
    }
  }),
]
