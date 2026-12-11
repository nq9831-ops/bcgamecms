// 09 号契约的 HTTP 实现：函数签名与 ApiClient 完全一致，页面无感知。
// 错误码 → i18n key 的映射集中在此，UI 仍只拿 result.message 交给 t()。
import { parseServerTime } from '@bcgame/fullend-contracts'
import type {
  ApiClient,
  AuthResult,
  Page,
  Verify2faInput,
} from '../contract'
import { apiRequest, newIdempotencyKey } from './client'
import type { ApiMeta, QueryValue } from './client'
import { ApiError } from './errors'
import { clearSession, getAccessToken, getRefreshToken, setSessionTokens } from './token'
import { syncServerTime } from '../../time/serverTime'
import * as W from './wire'

const WALLET_ID = 'wallet-cny'
const tableDeadlines = new Map<string, { roundId: string; closesAtMs: number }>()

/** 多个端点共用的合规与认证错误码。 */
const SHARED_ERROR_KEYS: Record<string, string> = {
  KYC_REQUIRED: 'wallet.withdraw.error.kycRequired',
  TOTP_REQUIRED: 'auth.error.totpRequired',
  INVALID_CODE: 'auth.error.invalidCode',
  WAGERING_UNFULFILLED: 'wallet.withdraw.error.wageringUnfulfilled',
  LIMIT_EXCEEDED: 'wallet.withdraw.error.limitExceeded',
  TOO_FREQUENT: 'wallet.withdraw.error.tooFrequent',
  RISK_DENIED: 'wallet.withdraw.error.riskDenied',
  RISK_REVIEW: 'wallet.withdraw.error.riskReview',
  ALREADY_CLAIMED: 'promo.error.alreadyClaimed',
  UNAUTHORIZED: 'auth.error.unauthenticated',
  UNAUTHENTICATED: 'auth.error.unauthenticated',
  // 负责任博彩限制态：充值/下注/领活动被服务端拒绝时共用同一套中性文案。
  RG_SELF_EXCLUDED: 'responsible.error.selfExcluded',
  RG_COOLING_OFF: 'responsible.error.coolingOff',
  RG_LIMIT_EXCEEDED: 'responsible.error.limitExceeded',
  RG_SESSION_LIMIT: 'responsible.error.sessionLimit',
  RG_DAILY_DURATION_LIMIT: 'responsible.error.dailyDurationLimit',
  RG_RESTRICTION_ACTIVE: 'responsible.error.restrictionActive',
  RG_INVALID_REQUEST: 'responsible.error.invalidRequest',
}

/** 负责任博彩错误码 → i18n key（供自助页与限制态按钮文案共用）。 */
export const RESPONSIBLE_ERROR_KEYS: Record<string, string> = {
  RG_SELF_EXCLUDED: 'responsible.error.selfExcluded',
  RG_COOLING_OFF: 'responsible.error.coolingOff',
  RG_LIMIT_EXCEEDED: 'responsible.error.limitExceeded',
  RG_SESSION_LIMIT: 'responsible.error.sessionLimit',
  RG_DAILY_DURATION_LIMIT: 'responsible.error.dailyDurationLimit',
  RG_RESTRICTION_ACTIVE: 'responsible.error.restrictionActive',
  RG_INVALID_REQUEST: 'responsible.error.invalidRequest',
}

/** 把 responsible 端点抛出的错误翻译为 i18n key；未知错误回落到通用文案。 */
export function responsibleErrorKey(error: unknown, fallback = 'responsible.error.generic'): string {
  return errorKey(error, RESPONSIBLE_ERROR_KEYS, fallback)
}

const BET_ERROR_KEYS: Record<string, string> = {
  BET_LIMIT_EXCEEDED: 'bet.error.limit',
  TABLE_LOCKED: 'game.error.tableLocked',
  ROUND_NOT_OPEN: 'game.error.tableLocked',
  GAME_NOT_ACCEPTING: 'game.error.tableLocked',
  TABLE_NOT_FOUND: 'game.error.tableNotFound',
  STAKE_OUT_OF_RANGE: 'game.error.stakeOutOfRange',
}

const DEPOSIT_ERROR_KEYS: Record<string, string> = {
  AMOUNT_OUT_OF_RANGE: 'wallet.error.amountOutOfRange',
  CHANNEL_NOT_FOUND: 'wallet.error.channelNotFound',
  // 网关对未就绪的链上自收款通道拒发地址（503）。
  CHAIN_COLLECTION_UNAVAILABLE: 'wallet.deposit.error.chainUnavailable',
}

const WITHDRAW_ERROR_KEYS: Record<string, string> = {
  ...SHARED_ERROR_KEYS,
  AMOUNT_OUT_OF_RANGE: 'wallet.error.amountOutOfRange',
  METHOD_NOT_FOUND: 'wallet.error.methodNotFound',
  INSUFFICIENT_FUNDS: 'wallet.error.insufficient',
  INSUFFICIENT_BALANCE: 'wallet.error.insufficient',
}

const PROMO_ERROR_KEYS: Record<string, string> = {
  PROMO_NOT_FOUND: 'promo.error.notFound',
  NOT_FOUND: 'promo.error.notFound',
  ALREADY_CLAIMED: 'promo.error.alreadyClaimed',
  PROMO_EXPIRED: 'promo.error.expired',
  PROGRESS_NOT_COMPLETED: 'promo.error.notCompleted',
}

const AUTH_ERROR_KEYS: Record<string, string> = {
  ...SHARED_ERROR_KEYS,
  INVALID_CREDENTIALS: 'auth.error.invalidCredentials',
}

function errorKey(error: unknown, map: Record<string, string>, fallback: string): string {
  if (!ApiError.is(error)) return fallback
  return map[error.code] ?? SHARED_ERROR_KEYS[error.code] ?? fallback
}

function queryValue(value: string | number | null | undefined): QueryValue {
  return value ?? undefined
}

function pageQuery(params: { cursor?: string | null; limit?: number }): Record<string, QueryValue> {
  return { cursor: queryValue(params.cursor), limit: params.limit }
}

function toPage<W, T>(data: W[], meta: ApiMeta, map: (wire: W) => T): Page<T> {
  return { items: data.map(map), nextCursor: meta.nextCursor, hasMore: meta.hasMore }
}

function isNotFound(error: unknown): boolean {
  return ApiError.is(error) && error.status === 404
}

// 网关登录/注册契约（W01）：{ username, password }，注册只回 user_id。
// 登录响应缺昵称，用登录名补齐；2FA 字段网关暂未提供。
async function loginRequest(
  body: { username: string; password: string; otp_code?: string },
  fallback: string,
): Promise<AuthResult> {
  try {
    const { data } = await apiRequest<W.WireGatewaySession>({
      method: 'POST',
      path: '/auth/login',
      body,
      idempotencyKey: newIdempotencyKey(),
    })
    const session = W.fromWireGatewaySession(data, body.username)
    setSessionTokens(session.accessToken, session.refreshToken ?? null)
    return { ok: true, session }
  } catch (error) {
    if (ApiError.is(error) && error.status === 401 && error.code === 'TOTP_REQUIRED') {
      return { ok: true, requires2fa: true }
    }
    return { ok: false, message: errorKey(error, AUTH_ERROR_KEYS, fallback) }
  }
}

export const remoteApi: ApiClient = {
  auth: {
    login: (input) =>
      loginRequest(
        {
          username: input.login,
          password: input.password,
          ...(input.otpCode === undefined ? {} : { otp_code: input.otpCode }),
        },
        'auth.error.unavailable',
      ),
    register: async (input) => {
      try {
        const { data } = await apiRequest<Omit<W.WireGatewaySession, 'user'> & { user_id: string }>({
          method: 'POST',
          path: '/auth/register',
          body: { username: input.login, password: input.password },
          idempotencyKey: newIdempotencyKey(),
        })
        const session = W.fromWireGatewaySession(data, input.login)
        setSessionTokens(session.accessToken, session.refreshToken ?? null)
        return { ok: true, session }
      } catch (error) {
        if (ApiError.is(error) && error.status === 401 && error.code === 'TOTP_REQUIRED') {
          return { ok: true, requires2fa: true }
        }
        return { ok: false, message: errorKey(error, AUTH_ERROR_KEYS, 'auth.error.unavailable') }
      }
    },
    verify2fa: async (_input: Verify2faInput) => ({
      // 网关暂未实现 2FA 校验端点；明确返回不可用而不是伪造登录。
      ok: false,
      message: 'auth.error.unavailable',
    }),
    logout: async () => {
      const refreshToken = getRefreshToken()
      const accessToken = getAccessToken()
      try {
        if (refreshToken) {
          await apiRequest<null>({
            method: 'POST', path: '/auth/logout', body: { refresh_token: refreshToken },
            refresh: false, retries: 0, timeoutMs: 5_000,
          })
        }
      } finally {
        const unchanged = getRefreshToken() === refreshToken && getAccessToken() === accessToken
        if (unchanged) clearSession()
      }
    },
    get2faStatus: async () => {
      const { data } = await apiRequest<W.WireGatewayTwoFaStatus>({ path: '/auth/2fa' })
      return W.fromWireTwoFaStatus(data)
    },
    enroll2fa: async () => {
      const { data } = await apiRequest<W.WireGatewayEnroll2fa>({
        method: 'POST',
        path: '/auth/2fa/enroll',
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWireEnroll2fa(data)
    },
    activate2fa: async (code) => {
      const { data } = await apiRequest<W.WireGatewayTwoFaStatus>({
        method: 'POST',
        path: '/auth/2fa/activate',
        body: { code },
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWireTwoFaStatus(data)
    },
    disable2fa: async (code) => {
      const { data } = await apiRequest<W.WireGatewayTwoFaStatus>({
        method: 'POST',
        path: '/auth/2fa/disable',
        body: { code },
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWireTwoFaStatus(data)
    },
  },

  kyc: {
    getStatus: async () => {
      const { data } = await apiRequest<W.WireGatewayKycStatus>({ path: '/kyc' })
      return W.fromWireKycStatus(data)
    },
    submit: async (input) => {
      const { data } = await apiRequest<W.WireGatewayKycStatus>({
        method: 'POST',
        path: '/kyc',
        body: W.toWireKycSubmit(input),
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWireKycStatus(data)
    },
    uploadDocument: async (input) => {
      const form = new FormData()
      form.append('kind', input.kind)
      form.append('file', input.file)
      const { data } = await apiRequest<W.WireGatewayKycUpload>({
        method: 'POST',
        path: '/kyc/files',
        body: form,
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWireKycUpload(data)
    },
  },

  lobby: {
    getBanners: async () => {
      const { data } = await apiRequest<W.WireBanner[]>({ path: '/banners' })
      return data.map(W.fromWireBanner)
    },
    getCmsBanners: async () => {
      const { data } = await apiRequest<W.WireDeliveryItem[]>({ path: '/content/home.banner' })
      return data.map(W.fromWireDeliveryItem)
    },
    listCategories: async () => {
      const { data } = await apiRequest<W.WireCategory[]>({ path: '/categories' })
      return data.map(W.fromWireCategory)
    },
    listGames: async (params = {}) => {
      const { data } = await apiRequest<W.WireGame[]>({
        path: '/games',
        query: { category_id: queryValue(params.categoryId) },
      })
      return data.map(W.fromWireGame)
    },
    listGamePage: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireGame[]>({
        path: '/games',
        query: {
          category_id: queryValue(params.categoryId),
          search: queryValue(params.search),
          cursor: queryValue(params.cursor),
          limit: params.limit,
        },
        signal: params.signal,
      })
      return toPage(data, meta, W.fromWireGame)
    },
    listRecentGames: async () => {
      const { data } = await apiRequest<W.WireGame[]>({ path: '/games/recent' })
      return data.map(W.fromWireGame)
    },
    searchGames: async (keyword, signal) => {
      const { data } = await apiRequest<W.WireGame[]>({
        path: '/games',
        query: { search: keyword },
        signal,
      })
      return data.map(W.fromWireGame)
    },
  },

  game: {
    getGame: async (id) => {
      try {
        const { data } = await apiRequest<W.WireGame>({
          path: `/games/${encodeURIComponent(id)}`,
        })
        return W.fromWireGame(data)
      } catch (error) {
        if (isNotFound(error)) return null
        throw error
      }
    },
    getTable: async (id) => {
      try {
        const { data, meta } = await apiRequest<W.WireTable>({
          path: `/tables/${encodeURIComponent(id)}`,
        })
        const serverTimeMs = meta.serverTime
          ? syncServerTime(parseServerTime(meta.serverTime, Date.now(), performance.now()).serverTimeMs)
          : undefined
        if (serverTimeMs === undefined) return W.fromWireTable(data)
        const previous = tableDeadlines.get(id)
        const candidateClosesAtMs = serverTimeMs + data.countdown_ms
        const closesAtMs = previous?.roundId === data.round_id
          ? Math.min(previous.closesAtMs, candidateClosesAtMs)
          : candidateClosesAtMs
        tableDeadlines.set(id, { roundId: data.round_id, closesAtMs })
        return W.fromWireTable(data, serverTimeMs, closesAtMs)
      } catch (error) {
        if (isNotFound(error)) return null
        throw error
      }
    },
    placeBet: async (input) => {
      // 网关下单要求携带 game_id 与盘口赔率；旧注单缺少桌台上下文时直接失败，
      // 避免发出必然 422 的请求。
      if (!input.gameId || !input.odds) {
        return { ok: false, message: 'bet.error.submit' }
      }
      try {
        const { data } = await apiRequest<{ bet_id: string; status: string }>({
          method: 'POST',
          path: '/bets',
          idempotencyKey: input.idempotencyKey || newIdempotencyKey(),
          body: {
            round_id: input.roundId,
            game_id: input.gameId,
            table_id: input.tableId,
            bet_type: `main.${input.market}`,
            selection: input.market,
            amount_minor: input.stakeMinor,
            currency: input.currency,
            odds: input.odds,
          },
        })
        return { ok: true, betId: data.bet_id }
      } catch (error) {
        return { ok: false, message: errorKey(error, BET_ERROR_KEYS, 'bet.error.submit') }
      }
    },
  },

  wallet: {
    getSummary: async () => {
      const { data } = await apiRequest<{ wallets: W.WireGatewayWallet[] }>({ path: '/wallets' })
      const wallet = data.wallets.find((item) => item.currency === 'CNY') ?? data.wallets[0]
      if (!wallet) {
        throw new ApiError({ code: 'WALLET_NOT_FOUND', message: 'wallet not found', status: 404 })
      }
      return W.fromWireGatewayWallet(wallet)
    },
    listTransactions: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireTx[]>({
        path: `/wallets/${WALLET_ID}/transactions`,
        query: { ...pageQuery(params), type: queryValue(params.type?.toUpperCase()) },
        signal: params.signal,
      })
      return toPage(data, meta, W.fromWireTx)
    },
    listDepositChannels: async () => {
      const { data } = await apiRequest<W.WireDepositChannel[]>({ path: '/payment/channels' })
      return data.map(W.fromWireDepositChannel)
    },
    createDepositOrder: async (input, options) => {
      try {
        const { data } = await apiRequest<W.WireCreateDepositData>({
          method: 'POST',
          path: '/deposits',
          idempotencyKey: options?.idempotencyKey ?? newIdempotencyKey(),
          // 网关要求显式币种；H5 目前只有 CNY 主钱包。
          body: { channel_id: input.channelId, currency: 'CNY', amount_minor: input.amountMinor },
        })
        // 就绪的链上自收款通道会在响应中附带 pay_address/chain/pay_amount_minor，
        // 由 wire 映射透传为 payAddress/chain/payAmountMinor；法币通道保持旧形态。
        return W.fromWireCreateDepositData(data)
      } catch (error) {
        return {
          ok: false,
          message: errorKey(error, DEPOSIT_ERROR_KEYS, 'wallet.deposit.error.createFailed'),
        }
      }
    },
    confirmDepositOrder: async () => ({
      ok: false,
      message: 'wallet.deposit.error.confirmFailed',
    }),
    listWithdrawMethods: async () => {
      const { data } = await apiRequest<W.WireWithdrawMethod[]>({
        path: '/payment/withdraw-methods',
      })
      return data.map(W.fromWireWithdrawMethod)
    },
    submitWithdraw: async (input, options) => {
      try {
        const { data } = await apiRequest<{
          order_id: string
          status: string
          status_text: string
          amount_minor?: number
          fee_minor?: number
          currency?: string
        }>({
          method: 'POST',
          path: '/withdrawals',
          idempotencyKey: options?.idempotencyKey ?? newIdempotencyKey(),
          body: {
            ...(input.methodId === undefined ? {} : { method_id: input.methodId }),
            ...(input.payeeId === undefined ? {} : { payee_id: input.payeeId }),
            currency: 'CNY',
            amount_minor: input.amountMinor,
            ...(input.otpCode === undefined ? {} : { otp_code: input.otpCode }),
          },
        })
        return {
          ok: true,
          requestId: data.order_id,
          ...(data.amount_minor === undefined ? {} : { amountMinor: data.amount_minor }),
          ...(data.fee_minor === undefined ? {} : { feeMinor: data.fee_minor }),
          ...(data.currency === undefined ? {} : { currency: data.currency }),
        }
      } catch (error) {
        return {
          ok: false,
          message: errorKey(error, WITHDRAW_ERROR_KEYS, 'wallet.withdraw.error.submitFailed'),
        }
      }
    },
    listDepositOrders: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireGatewayDepositOrder[]>({
        path: '/deposits',
        query: {
          status: queryValue(params.status),
          cursor: queryValue(params.cursor),
          limit: params.limit,
        },
        signal: params.signal,
      })
      return toPage(data, meta, W.fromWireDepositOrder)
    },
    listWithdrawalOrders: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireGatewayWithdrawalOrder[]>({
        path: '/withdrawals',
        query: {
          ...pageQuery(params),
          status: queryValue(params.status),
        },
        signal: params.signal,
      })
      return toPage(data, meta, W.fromWireWithdrawalOrder)
    },
    getDepositOrder: async (id) => {
      try {
        const { data } = await apiRequest<W.WireGatewayDepositOrder>({
          path: `/deposits/${encodeURIComponent(id)}`,
        })
        return W.fromWireDepositOrder(data)
      } catch (error) {
        if (isNotFound(error)) return null
        throw error
      }
    },
    listPayees: async () => {
      const { data } = await apiRequest<W.WireGatewayPayee[]>({ path: '/payees' })
      return data.map(W.fromWirePayee)
    },
    createPayee: async (input) => {
      const { data } = await apiRequest<W.WireGatewayPayee>({
        method: 'POST',
        path: '/payees',
        body: W.toWireCreatePayee(input),
        idempotencyKey: newIdempotencyKey(),
      })
      return W.fromWirePayee(data)
    },
    deletePayee: async (id) => {
      await apiRequest<null>({
        method: 'DELETE',
        path: `/payees/${encodeURIComponent(id)}`,
      })
    },
    submitPayeeVerification: async (id) => {
      const { data } = await apiRequest<{ verification_id: string; status: number }>({
        method: 'POST',
        path: `/payees/${encodeURIComponent(id)}/verification`,
        idempotencyKey: newIdempotencyKey(),
      })
      return { verificationId: data.verification_id }
    },
    getPayeeVerification: async (id) => {
      const { data } = await apiRequest<{
        id?: string
        payee_id?: string
        status: number
        submitted_at?: string
        reviewed_at?: string | null
        reject_code?: string | null
      }>({ path: `/payees/${encodeURIComponent(id)}/verification` })
      return {
        id: data.id,
        payeeId: data.payee_id ?? id,
        status: data.status,
        submittedAtMs: W.fromWireTime(data.submitted_at) ?? undefined,
        reviewedAtMs: W.fromWireTime(data.reviewed_at) ?? undefined,
        rejectCode: data.reject_code ?? undefined,
      }
    },
  },

  records: {
    listBets: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireBet[]>({
        path: '/bets',
        query: {
          ...pageQuery(params),
          status: queryValue(params.status === 'all' ? undefined : params.status),
          created_from: params.fromMs === undefined ? undefined : W.toWireTime(params.fromMs),
        },
        signal: params.signal,
      })
      return toPage(data, meta, W.fromWireBet)
    },
    getBet: async (id) => {
      try {
        const { data } = await apiRequest<W.WireBet>({
          path: `/bets/${encodeURIComponent(id)}`,
        })
        return W.fromWireBet(data)
      } catch (error) {
        if (isNotFound(error)) return null
        throw error
      }
    },
  },

  promo: {
    listPromos: async () => {
      const { data } = await apiRequest<W.WirePromo[]>({ path: '/promotions' })
      return data.map(W.fromWirePromo)
    },
    claimPromo: async (id) => {
      try {
        await apiRequest<{ claimed: boolean }>({
          method: 'POST',
          path: `/promotions/${encodeURIComponent(id)}/claim`,
          idempotencyKey: newIdempotencyKey(),
        })
        return { ok: true }
      } catch (error) {
        return {
          ok: false,
          message: errorKey(error, PROMO_ERROR_KEYS, 'promo.error.unknown'),
        }
      }
    },
  },

  profile: {
    getProfile: async () => {
      const { data } = await apiRequest<W.WireGatewayProfile>({ path: '/me' })
      return W.fromWireGatewayProfile(data)
    },
  },

  agent: {
    getSummary: async () => {
      const { data } = await apiRequest<W.WireAgentSummary>({ path: '/agent/summary' })
      return W.fromWireAgentSummary(data)
    },
    listDownlines: async () => {
      const { data } = await apiRequest<W.WireDownline[]>({ path: '/agent/subordinates' })
      return data.map(W.fromWireDownline)
    },
    listReport: async (params = {}) => {
      const { data } = await apiRequest<W.WireAgentReport[]>({
        path: '/agent/commissions',
        query: { days: params.days },
      })
      return data.map(W.fromWireAgentReport)
    },
  },

  responsible: {
    getStatus: async (currency) => {
      const { data } = await apiRequest<W.WireResponsibleStatus>({
        path: '/rg/status',
        query: { currency: queryValue(currency) },
      })
      return W.fromWireResponsibleStatus(data)
    },
    getStats: async (currency) => {
      const { data } = await apiRequest<W.WireResponsibleStats>({
        path: '/rg/stats',
        query: { currency: queryValue(currency) },
      })
      return W.fromWireResponsibleStats(data)
    },
    setLimit: async (input) => {
      const { data } = await apiRequest<W.WireSetLimitResult>({
        method: 'POST',
        path: '/rg/limits',
        body: W.toWireSetLimitInput(input),
      })
      return W.fromWireSetLimitResult(data)
    },
    cancelLimitChange: async (id) => {
      await apiRequest<null>({
        method: 'DELETE',
        path: `/rg/limits/changes/${encodeURIComponent(id)}`,
      })
    },
    startCoolingOff: async (duration) => {
      await apiRequest<W.WireResponsibleRestriction>({
        method: 'POST',
        path: '/rg/cooling-off',
        body: { duration },
      })
    },
    startSelfExclusion: async (duration) => {
      await apiRequest<W.WireResponsibleRestriction>({
        method: 'POST',
        path: '/rg/self-exclusion',
        body: { duration, confirm: true },
      })
    },
    activity: async (sessionId) => {
      const { data } = await apiRequest<{ reminders: W.WireResponsibleReminder[] }>({
        method: 'POST',
        path: '/rg/activity',
        body: { session_id: sessionId },
      })
      return data.reminders.map(W.fromWireResponsibleReminder)
    },
    ackReminder: async (id) => {
      await apiRequest<null>({
        method: 'POST',
        path: `/rg/reminders/${encodeURIComponent(id)}/ack`,
      })
    },
  },
}
