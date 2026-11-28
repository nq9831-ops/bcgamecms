// 09 号契约的 HTTP 实现：函数签名与 ApiClient 完全一致，页面无感知。
// 错误码 → i18n key 的映射集中在此，UI 仍只拿 result.message 交给 t()。
import type {
  ApiClient,
  AuthResult,
  Page,
  Verify2faInput,
} from '../contract'
import { apiRequest, newIdempotencyKey } from './client'
import type { ApiMeta, QueryValue } from './client'
import { ApiError } from './errors'
import { setAccessToken } from './token'
import * as W from './wire'

const WALLET_ID = 'wallet-cny'

const BET_ERROR_KEYS: Record<string, string> = {
  BET_LIMIT_EXCEEDED: 'bet.error.limit',
  TABLE_LOCKED: 'game.error.tableLocked',
  TABLE_NOT_FOUND: 'game.error.tableNotFound',
  STAKE_OUT_OF_RANGE: 'game.error.stakeOutOfRange',
}

const DEPOSIT_ERROR_KEYS: Record<string, string> = {
  AMOUNT_OUT_OF_RANGE: 'wallet.error.amountOutOfRange',
  CHANNEL_NOT_FOUND: 'wallet.error.channelNotFound',
}

const WITHDRAW_ERROR_KEYS: Record<string, string> = {
  AMOUNT_OUT_OF_RANGE: 'wallet.error.amountOutOfRange',
  METHOD_NOT_FOUND: 'wallet.error.methodNotFound',
  INSUFFICIENT_FUNDS: 'wallet.error.insufficient',
}

const PROMO_ERROR_KEYS: Record<string, string> = {
  PROMO_NOT_FOUND: 'promo.error.notFound',
  ALREADY_CLAIMED: 'promo.error.alreadyClaimed',
  PROMO_EXPIRED: 'promo.error.expired',
  PROGRESS_NOT_COMPLETED: 'promo.error.notCompleted',
}

const AUTH_ERROR_KEYS: Record<string, string> = {
  INVALID_CREDENTIALS: 'auth.error.invalidCredentials',
  INVALID_CODE: 'auth.error.invalidCode',
  UNAUTHORIZED: 'auth.error.invalidCredentials',
}

function errorKey(error: unknown, map: Record<string, string>, fallback: string): string {
  if (ApiError.is(error)) return map[error.code] ?? fallback
  return fallback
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

async function authRequest(
  path: string,
  body: unknown,
  fallback: string,
): Promise<AuthResult> {
  try {
    const { data } = await apiRequest<W.WireAuthSession>({
      method: 'POST',
      path,
      body,
      idempotencyKey: newIdempotencyKey(),
    })
    const session = W.fromWireAuthSession(data)
    // 需要二次验证时不落 token（09 §2.1：2FA 通过后才签发）。
    if (!session.requires2fa) setAccessToken(session.accessToken)
    return { ok: true, session }
  } catch (error) {
    return { ok: false, message: errorKey(error, AUTH_ERROR_KEYS, fallback) }
  }
}

export const remoteApi: ApiClient = {
  auth: {
    login: (input) =>
      authRequest(
        '/auth/login',
        { login: input.login, password: input.password, otp_code: input.otpCode },
        'auth.error.unavailable',
      ),
    register: (input) =>
      authRequest(
        '/auth/register',
        { login: input.login, password: input.password, invite_code: input.inviteCode },
        'auth.error.unavailable',
      ),
    verify2fa: (input: Verify2faInput) =>
      authRequest(
        '/auth/2fa/verify',
        { challenge_id: input.challengeId, code: input.code },
        'auth.error.unavailable',
      ),
    logout: async () => {
      try {
        await apiRequest<null>({ method: 'POST', path: '/auth/logout' })
      } finally {
        setAccessToken(null)
      }
    },
  },

  lobby: {
    getBanners: async () => {
      const { data } = await apiRequest<W.WireBanner[]>({ path: '/banners' })
      return data.map(W.fromWireBanner)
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
    listRecentGames: async () => {
      const { data } = await apiRequest<W.WireGame[]>({ path: '/games/recent' })
      return data.map(W.fromWireGame)
    },
    searchGames: async (keyword) => {
      const { data } = await apiRequest<W.WireGame[]>({
        path: '/games',
        query: { search: keyword },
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
        const { data } = await apiRequest<W.WireTable>({
          path: `/tables/${encodeURIComponent(id)}`,
        })
        return W.fromWireTable(data)
      } catch (error) {
        if (isNotFound(error)) return null
        throw error
      }
    },
    placeBet: async (input) => {
      try {
        const { data } = await apiRequest<{ bet_id: string; status: string }>({
          method: 'POST',
          path: '/bets',
          idempotencyKey: input.idempotencyKey || newIdempotencyKey(),
          body: {
            table_id: input.tableId,
            round_id: input.roundId,
            currency: input.currency,
            client_ts: W.toWireTime(Date.now()),
            items: [{ market: input.market, amount_minor: input.stakeMinor }],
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
      const { data } = await apiRequest<W.WireWallet[]>({ path: '/wallets' })
      const wallet = data.find((item) => item.currency === 'CNY') ?? data[0]
      if (!wallet) {
        throw new ApiError({ code: 'WALLET_NOT_FOUND', message: 'wallet not found', status: 404 })
      }
      return W.fromWireWallet(wallet)
    },
    listTransactions: async (params = {}) => {
      const { data, meta } = await apiRequest<W.WireTx[]>({
        path: `/wallets/${WALLET_ID}/transactions`,
        query: { ...pageQuery(params), type: queryValue(params.type?.toUpperCase()) },
      })
      return toPage(data, meta, W.fromWireTx)
    },
    listDepositChannels: async () => {
      const { data } = await apiRequest<W.WireDepositChannel[]>({ path: '/payment/channels' })
      return data.map(W.fromWireDepositChannel)
    },
    createDepositOrder: async (input) => {
      try {
        const { data } = await apiRequest<{
          order_id: string
          status: string
          pay_url: string
        }>({
          method: 'POST',
          path: '/deposits',
          idempotencyKey: newIdempotencyKey(),
          body: { channel_id: input.channelId, amount_minor: input.amountMinor },
        })
        return { ok: true, orderId: data.order_id, payUrl: data.pay_url }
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
    submitWithdraw: async (input) => {
      try {
        const { data } = await apiRequest<{ request_id: string; status: string }>({
          method: 'POST',
          path: '/withdrawals',
          idempotencyKey: newIdempotencyKey(),
          body: { method_id: input.methodId, amount_minor: input.amountMinor },
        })
        return { ok: true, requestId: data.request_id }
      } catch (error) {
        return {
          ok: false,
          message: errorKey(error, WITHDRAW_ERROR_KEYS, 'wallet.withdraw.error.submitFailed'),
        }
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
      const { data } = await apiRequest<W.WireProfile>({ path: '/me' })
      return W.fromWireProfile(data)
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
}
