// 09 号契约的线上表示（snake_case + RFC3339）与 UI 类型（camelCase + 毫秒）的双向映射。
// msw handler 用 toWire* 产出，HTTP 客户端用 fromWire* 消费，两侧共用同一份映射保证一致。
import {
  fromWireMoney as parseSharedMoney,
  parseServerTime as parseSharedTime,
  toWireMoney as buildSharedMoney,
} from '@bcgame/fullend-contracts'
import type { Currency as SharedCurrency, WireMoney as SharedWireMoney } from '@bcgame/fullend-contracts'
import type {
  AgentReportItem,
  AgentSummary,
  Banner,
  BetMarket,
  BetRecord,
  BetStatus,
  CreatePayeeInput,
  Currency,
  DepositChain,
  DepositChannel,
  DepositMethod,
  DepositOrder,
  DepositOrderResult,
  DeliveryItem,
  Downline,
  Enroll2faResult,
  Game,
  GameCategory,
  GameStatus,
  KycDocumentType,
  KycReviewStatus,
  KycStatus,
  KycStatusResponse,
  KycSubmitInput,
  OrderStatus,
  Payee,
  PayeeMethod,
  ProfileSummary,
  PromoItem,
  ResponsibleLimit,
  ResponsibleLimitKind,
  ResponsibleLimitPeriod,
  ResponsiblePending,
  ResponsiblePeriodStats,
  ResponsibleReminder,
  ResponsibleRestriction,
  ResponsibleRestrictionKind,
  ResponsibleStats,
  ResponsibleStatus,
  ResponsibleUsage,
  HelpResource,
  RoadmapItem,
  RoadmapResult,
  SetLimitInput,
  SetLimitResult,
  TableState,
  TableStatus,
  TxItem,
  TxStatus,
  TxType,
  TwoFaStatus,
  WalletSummary,
  WithdrawalOrder,
  WithdrawMethod,
} from '../types'
import type { AuthSession, AuthUser } from '../contract'

/* ============ 基础类型 ============ */

/** 金额对象（09 §1）：整数最小单位 + 币种，禁止浮点。 */
export type WireMoney = {
  amount_minor: number
  currency: Currency
}

export function toWireMoney(amountMinor: number, currency: Currency): WireMoney {
  // shared contract 的币种枚举跟随 Go ledger；H5 的 legacy BTC 仅在适配层保留。
  return buildSharedMoney(amountMinor, currency as SharedCurrency) as WireMoney
}

export function fromWireMoney(money: WireMoney | undefined | null, fallback: Currency = 'CNY'): {
  amountMinor: number
  currency: Currency
} {
  if (money == null) return { amountMinor: 0, currency: fallback }
  return parseSharedMoney(money as SharedWireMoney) as { amountMinor: number; currency: Currency }
}

/** 时间：RFC3339 UTC 字符串（09 §1）↔ 毫秒时间戳。 */
export function toWireTime(ms: number): string {
  return new Date(ms).toISOString()
}

export function fromWireTime(value: string | null | undefined): number | null {
  if (!value) return null
  try {
    return parseSharedTime(value, 0, 0).serverTimeMs
  } catch {
    return null
  }
}

export type WireMeta = {
  request_id?: string
  next_cursor?: string | null
  has_more?: boolean
  server_time?: string
}

/* ============ 大厅 ============ */

export type WireBanner = { id: string; title: string; image_url: string; link: string }

export function toWireBanner(banner: Banner): WireBanner {
  return { id: banner.id, title: banner.title, image_url: banner.imageUrl, link: banner.link }
}

export function fromWireBanner(wire: WireBanner): Banner {
  return { id: wire.id, title: wire.title, imageUrl: wire.image_url, link: wire.link }
}

/** CMS 投放条目（/v1/content/{slot}）的线上表示。 */
export type WireDeliveryItem = {
  content_id: string
  type: string
  version: number
  payload: unknown
  priority: number
  weight: number
}

export function fromWireDeliveryItem(wire: WireDeliveryItem): DeliveryItem {
  return {
    contentId: wire.content_id,
    type: wire.type,
    version: wire.version,
    payload: wire.payload,
    priority: wire.priority,
    weight: wire.weight,
  }
}

export function toWireDeliveryItem(item: DeliveryItem): WireDeliveryItem {
  return {
    content_id: item.contentId,
    type: item.type,
    version: item.version,
    payload: item.payload,
    priority: item.priority,
    weight: item.weight,
  }
}

export type WireCategory = { id: string; name: string; sort: number }

export function toWireCategory(category: GameCategory): WireCategory {
  return { id: category.id, name: category.name, sort: category.sort }
}

export function fromWireCategory(wire: WireCategory): GameCategory {
  return { id: wire.id, name: wire.name, sort: wire.sort }
}

const GAME_STATUS_TO_WIRE: Record<GameStatus, 'ONLINE' | 'MAINTENANCE'> = {
  online: 'ONLINE',
  maintenance: 'MAINTENANCE',
}

const GAME_STATUS_FROM_WIRE: Record<'ONLINE' | 'MAINTENANCE', GameStatus> = {
  ONLINE: 'online',
  MAINTENANCE: 'maintenance',
}

export type WireGame = {
  id: string
  name: string
  provider: string
  category_id: string
  cover_url: string
  status: 'ONLINE' | 'MAINTENANCE'
  is_hot: boolean
  is_new: boolean
}

export function toWireGame(game: Game): WireGame {
  return {
    id: game.id,
    name: game.name,
    provider: game.provider,
    category_id: game.categoryId,
    cover_url: game.coverUrl,
    status: GAME_STATUS_TO_WIRE[game.status],
    is_hot: game.isHot,
    is_new: game.isNew,
  }
}

export function fromWireGame(wire: WireGame): Game {
  return {
    id: wire.id,
    name: wire.name,
    provider: wire.provider,
    categoryId: wire.category_id,
    coverUrl: wire.cover_url,
    status: GAME_STATUS_FROM_WIRE[wire.status] ?? 'online',
    isHot: wire.is_hot,
    isNew: wire.is_new,
  }
}

/* ============ 桌台 ============ */

const TABLE_STATUS_TO_WIRE: Record<TableStatus, 'OPEN' | 'LOCKED' | 'MAINTENANCE'> = {
  open: 'OPEN',
  locked: 'LOCKED',
  maintenance: 'MAINTENANCE',
}

const TABLE_STATUS_FROM_WIRE: Record<'OPEN' | 'LOCKED' | 'MAINTENANCE', TableStatus> = {
  OPEN: 'open',
  LOCKED: 'locked',
  MAINTENANCE: 'maintenance',
}

export type WireRoadmapItem = { round_id: string; result: RoadmapResult; at: string }

export type WireTable = {
  id: string
  game_id: string
  name: string
  status: 'OPEN' | 'LOCKED' | 'MAINTENANCE'
  round_id: string
  countdown_ms: number
  limits: { min: WireMoney; max: WireMoney }
  currency: Currency
  odds: Record<BetMarket, string>
  roadmap: WireRoadmapItem[]
}

export function toWireRoadmapItem(item: RoadmapItem): WireRoadmapItem {
  return { round_id: item.roundId, result: item.result, at: toWireTime(item.atMs) }
}

export function toWireTable(table: TableState): WireTable {
  return {
    id: table.id,
    game_id: table.gameId,
    name: table.name,
    status: TABLE_STATUS_TO_WIRE[table.status],
    round_id: table.roundId,
    countdown_ms: table.countdownMs,
    limits: {
      min: toWireMoney(table.limitMinMinor, table.currency),
      max: toWireMoney(table.limitMaxMinor, table.currency),
    },
    currency: table.currency,
    odds: { ...table.odds },
    roadmap: table.roadmap.map(toWireRoadmapItem),
  }
}

export function fromWireTable(
  wire: WireTable,
  serverTimeMs = Date.now(),
  closesAtMs = serverTimeMs + wire.countdown_ms,
): TableState {
  return {
    id: wire.id,
    gameId: wire.game_id,
    name: wire.name,
    status: TABLE_STATUS_FROM_WIRE[wire.status] ?? 'maintenance',
    roundId: wire.round_id,
    serverTimeMs,
    closesAtMs,
    countdownMs: Math.max(0, closesAtMs - serverTimeMs),
    limitMinMinor: wire.limits.min.amount_minor,
    limitMaxMinor: wire.limits.max.amount_minor,
    currency: wire.currency,
    odds: { ...wire.odds },
    roadmap: wire.roadmap.map((cell) => ({
      roundId: cell.round_id,
      result: cell.result,
      atMs: fromWireTime(cell.at) ?? 0,
    })),
  }
}

/* ============ 注单 ============ */

export type WireBetStatus = 'PENDING' | 'WON' | 'LOST' | 'VOID'

const BET_STATUS_TO_WIRE: Record<BetStatus, WireBetStatus> = {
  pending: 'PENDING',
  won: 'WON',
  lost: 'LOST',
  void: 'VOID',
}

const BET_STATUS_FROM_WIRE: Record<WireBetStatus, BetStatus> = {
  PENDING: 'pending',
  WON: 'won',
  LOST: 'lost',
  VOID: 'void',
}

export type WireBet = {
  id: string
  table_id: string
  table_name: string
  game_name: string
  round_id: string
  market: BetMarket
  odds: string
  stake: WireMoney
  payout: WireMoney
  status: WireBetStatus
  created_at: string
  settled_at: string | null
}

export function toWireBet(bet: BetRecord): WireBet {
  return {
    id: bet.id,
    table_id: bet.tableId,
    table_name: bet.tableName,
    game_name: bet.gameName,
    round_id: bet.roundId,
    market: bet.market,
    odds: bet.odds,
    stake: toWireMoney(bet.stakeMinor, bet.currency),
    payout: toWireMoney(bet.payoutMinor, bet.currency),
    status: BET_STATUS_TO_WIRE[bet.status],
    created_at: toWireTime(bet.createdAtMs),
    settled_at: bet.settledAtMs === null ? null : toWireTime(bet.settledAtMs),
  }
}

export function fromWireBet(wire: WireBet): BetRecord {
  const stake = fromWireMoney(wire.stake)
  return {
    id: wire.id,
    tableId: wire.table_id,
    tableName: wire.table_name,
    gameName: wire.game_name,
    roundId: wire.round_id,
    market: wire.market,
    odds: wire.odds,
    stakeMinor: stake.amountMinor,
    payoutMinor: fromWireMoney(wire.payout, stake.currency).amountMinor,
    currency: stake.currency,
    status: BET_STATUS_FROM_WIRE[wire.status] ?? 'pending',
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
    settledAtMs: fromWireTime(wire.settled_at),
  }
}

/* ============ 钱包流水 ============ */

export type WireTxType = 'DEPOSIT' | 'WITHDRAW' | 'BET' | 'WIN' | 'BONUS' | 'COMMISSION'
export type WireTxStatus = 'SUCCESS' | 'PENDING' | 'FAILED'

const TX_TYPE_TO_WIRE: Record<TxType, WireTxType> = {
  deposit: 'DEPOSIT',
  withdraw: 'WITHDRAW',
  bet: 'BET',
  win: 'WIN',
  bonus: 'BONUS',
  commission: 'COMMISSION',
}

const TX_TYPE_FROM_WIRE: Record<WireTxType, TxType> = {
  DEPOSIT: 'deposit',
  WITHDRAW: 'withdraw',
  BET: 'bet',
  WIN: 'win',
  BONUS: 'bonus',
  COMMISSION: 'commission',
}

const TX_STATUS_TO_WIRE: Record<TxStatus, WireTxStatus> = {
  success: 'SUCCESS',
  pending: 'PENDING',
  failed: 'FAILED',
}

const TX_STATUS_FROM_WIRE: Record<WireTxStatus, TxStatus> = {
  SUCCESS: 'success',
  PENDING: 'pending',
  FAILED: 'failed',
}

export type WireTx = {
  id: string
  type: WireTxType
  amount: WireMoney
  balance_after: WireMoney
  status: WireTxStatus
  memo: string
  created_at: string
}

export function toWireTx(tx: TxItem): WireTx {
  return {
    id: tx.id,
    type: TX_TYPE_TO_WIRE[tx.type],
    amount: toWireMoney(tx.amountMinor, tx.currency),
    balance_after: toWireMoney(tx.balanceAfterMinor, tx.currency),
    status: TX_STATUS_TO_WIRE[tx.status],
    memo: tx.memo,
    created_at: toWireTime(tx.createdAtMs),
  }
}

export function fromWireTx(wire: WireTx): TxItem {
  const amount = fromWireMoney(wire.amount)
  return {
    id: wire.id,
    type: TX_TYPE_FROM_WIRE[wire.type] ?? 'bet',
    amountMinor: amount.amountMinor,
    balanceAfterMinor: fromWireMoney(wire.balance_after, amount.currency).amountMinor,
    currency: amount.currency,
    status: TX_STATUS_FROM_WIRE[wire.status] ?? 'pending',
    memo: wire.memo,
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
  }
}

/* ============ 钱包概览 ============ */

export type WireWallet = {
  id: string
  currency: Currency
  available: WireMoney
  locked: WireMoney
  bonus: WireMoney
}

export function toWireWallet(wallet: WalletSummary, id = 'wallet-cny'): WireWallet {
  return {
    id,
    currency: wallet.currency,
    available: toWireMoney(wallet.availableMinor, wallet.currency),
    locked: toWireMoney(wallet.lockedMinor, wallet.currency),
    bonus: toWireMoney(wallet.bonusMinor, wallet.currency),
  }
}

export function fromWireWallet(wire: WireWallet): WalletSummary {
  return {
    currency: wire.currency,
    availableMinor: wire.available.amount_minor,
    lockedMinor: wire.locked.amount_minor,
    // 09 契约暂无待结算口径，保持 0 直到服务端提供。
    pendingMinor: 0,
    bonusMinor: wire.bonus.amount_minor,
  }
}

/* ============ 充值 / 提现通道 ============ */

const DEPOSIT_METHOD_TO_WIRE: Record<DepositMethod, 'BANK' | 'ALIPAY' | 'WECHAT' | 'USDT'> = {
  bank: 'BANK',
  alipay: 'ALIPAY',
  wechat: 'WECHAT',
  usdt: 'USDT',
}

const DEPOSIT_METHOD_FROM_WIRE: Record<'BANK' | 'ALIPAY' | 'WECHAT' | 'USDT', DepositMethod> = {
  BANK: 'bank',
  ALIPAY: 'alipay',
  WECHAT: 'wechat',
  USDT: 'usdt',
}

export type WireDepositChannel = {
  id: string
  name: string
  method: 'BANK' | 'ALIPAY' | 'WECHAT' | 'USDT'
  min: WireMoney
  max: WireMoney
  fee_bps: number
  eta_minutes: number
  currency: Currency
}

export function toWireDepositChannel(channel: DepositChannel): WireDepositChannel {
  return {
    id: channel.id,
    name: channel.name,
    method: DEPOSIT_METHOD_TO_WIRE[channel.method],
    min: toWireMoney(channel.minMinor, channel.currency),
    max: toWireMoney(channel.maxMinor, channel.currency),
    fee_bps: channel.feeBps,
    eta_minutes: channel.etaMinutes,
    currency: channel.currency,
  }
}

export function fromWireDepositChannel(wire: WireDepositChannel): DepositChannel {
  return {
    id: wire.id,
    name: wire.name,
    method: DEPOSIT_METHOD_FROM_WIRE[wire.method] ?? 'bank',
    minMinor: wire.min.amount_minor,
    maxMinor: wire.max.amount_minor,
    feeBps: wire.fee_bps,
    etaMinutes: wire.eta_minutes,
    currency: wire.currency,
  }
}

export type WireWithdrawMethod = {
  id: string
  name: string
  method: string
  min: WireMoney
  max: WireMoney
  fee: WireMoney
  eta_minutes: number
  currency: Currency
}

export function toWireWithdrawMethod(method: WithdrawMethod): WireWithdrawMethod {
  return {
    id: method.id,
    name: method.name,
    method: method.method.toUpperCase(),
    min: toWireMoney(method.minMinor, method.currency),
    max: toWireMoney(method.maxMinor, method.currency),
    fee: toWireMoney(method.feeMinor, method.currency),
    eta_minutes: method.etaMinutes,
    currency: method.currency,
  }
}

export function fromWireWithdrawMethod(wire: WireWithdrawMethod): WithdrawMethod {
  return {
    id: wire.id,
    name: wire.name,
    method: wire.method.toLowerCase() as WithdrawMethod['method'],
    minMinor: wire.min.amount_minor,
    maxMinor: wire.max.amount_minor,
    feeMinor: wire.fee.amount_minor,
    etaMinutes: wire.eta_minutes,
    currency: wire.currency,
  }
}

/* ============ 活动 ============ */

export type WirePromo = {
  id: string
  title: string
  description: string
  tag: string
  reward: WireMoney
  ends_at: string
  claimed: boolean
  progress: number
  required_minor?: number
  accrued_minor?: number
  wagering_status?: 'active' | 'completed'
}

export function toWirePromo(promo: PromoItem): WirePromo {
  return {
    id: promo.id,
    title: promo.title,
    description: promo.description,
    tag: promo.tag,
    reward: toWireMoney(promo.rewardMinor, promo.currency),
    ends_at: toWireTime(promo.endsAtMs),
    claimed: promo.claimed,
    progress: promo.progress,
    ...(promo.requiredMinor === undefined ? {} : { required_minor: promo.requiredMinor }),
    ...(promo.accruedMinor === undefined ? {} : { accrued_minor: promo.accruedMinor }),
    ...(promo.wageringStatus === undefined ? {} : { wagering_status: promo.wageringStatus }),
  }
}

export function fromWirePromo(wire: WirePromo): PromoItem {
  return {
    id: wire.id,
    title: wire.title,
    description: wire.description,
    tag: wire.tag,
    rewardMinor: wire.reward.amount_minor,
    currency: wire.reward.currency,
    endsAtMs: fromWireTime(wire.ends_at) ?? 0,
    claimed: wire.claimed,
    progress: wire.progress,
    ...(wire.required_minor === undefined ? {} : { requiredMinor: wire.required_minor }),
    ...(wire.accrued_minor === undefined ? {} : { accruedMinor: wire.accrued_minor }),
    ...(wire.wagering_status === undefined ? {} : { wageringStatus: wire.wagering_status }),
  }
}

/* ============ 个人中心 ============ */

const KYC_TO_WIRE: Record<KycStatus, 'NONE' | 'PENDING' | 'VERIFIED'> = {
  none: 'NONE',
  pending: 'PENDING',
  verified: 'VERIFIED',
}

const KYC_FROM_WIRE: Record<'NONE' | 'PENDING' | 'VERIFIED', KycStatus> = {
  NONE: 'none',
  PENDING: 'pending',
  VERIFIED: 'verified',
}

export type WireProfile = {
  user_id: string
  nickname: string
  vip_level: number
  currency: Currency
  kyc_level: 'NONE' | 'PENDING' | 'VERIFIED'
  vip_points: number
  bets_count: number
  created_at: string
}

export function toWireProfile(profile: ProfileSummary): WireProfile {
  return {
    user_id: profile.userId,
    nickname: profile.nickname,
    vip_level: profile.level,
    currency: profile.currency,
    kyc_level: KYC_TO_WIRE[profile.kycStatus],
    vip_points: profile.vipPoints,
    bets_count: profile.betsCount,
    created_at: toWireTime(profile.createdAtMs),
  }
}

export function fromWireProfile(wire: WireProfile): ProfileSummary {
  return {
    userId: wire.user_id,
    nickname: wire.nickname,
    level: wire.vip_level,
    currency: wire.currency,
    kycStatus: KYC_FROM_WIRE[wire.kyc_level] ?? 'none',
    vipPoints: wire.vip_points,
    betsCount: wire.bets_count,
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
  }
}

/* ============ 代理 ============ */

export type WireAgentSummary = {
  code: string
  level: number
  downline_count: number
  commission: WireMoney
  month_bet: WireMoney
  month_commission: WireMoney
}

export function toWireAgentSummary(summary: AgentSummary): WireAgentSummary {
  return {
    code: summary.code,
    level: summary.level,
    downline_count: summary.downlineCount,
    commission: toWireMoney(summary.commissionMinor, summary.currency),
    month_bet: toWireMoney(summary.monthBetMinor, summary.currency),
    month_commission: toWireMoney(summary.monthCommissionMinor, summary.currency),
  }
}

export function fromWireAgentSummary(wire: WireAgentSummary): AgentSummary {
  return {
    code: wire.code,
    level: wire.level,
    downlineCount: wire.downline_count,
    commissionMinor: wire.commission.amount_minor,
    monthBetMinor: wire.month_bet.amount_minor,
    monthCommissionMinor: wire.month_commission.amount_minor,
    currency: wire.commission.currency,
  }
}

export type WireDownline = {
  id: string
  nickname: string
  level: number
  joined_at: string
  month_bet: WireMoney
  month_commission: WireMoney
}

export function toWireDownline(downline: Downline): WireDownline {
  return {
    id: downline.id,
    nickname: downline.nickname,
    level: downline.level,
    joined_at: toWireTime(downline.joinedAtMs),
    month_bet: toWireMoney(downline.monthBetMinor, downline.currency),
    month_commission: toWireMoney(downline.monthCommissionMinor, downline.currency),
  }
}

export function fromWireDownline(wire: WireDownline): Downline {
  return {
    id: wire.id,
    nickname: wire.nickname,
    level: wire.level,
    joinedAtMs: fromWireTime(wire.joined_at) ?? 0,
    monthBetMinor: wire.month_bet.amount_minor,
    monthCommissionMinor: wire.month_commission.amount_minor,
    currency: wire.month_bet.currency,
  }
}

export type WireAgentReport = {
  date: string
  bet_count: number
  bet: WireMoney
  commission: WireMoney
}

export function toWireAgentReport(item: AgentReportItem): WireAgentReport {
  return {
    date: item.date,
    bet_count: item.betCount,
    bet: toWireMoney(item.betMinor, item.currency),
    commission: toWireMoney(item.commissionMinor, item.currency),
  }
}

export function fromWireAgentReport(wire: WireAgentReport): AgentReportItem {
  return {
    date: wire.date,
    betCount: wire.bet_count,
    betMinor: wire.bet.amount_minor,
    commissionMinor: wire.commission.amount_minor,
    currency: wire.bet.currency,
  }
}

/* ============ 认证 ============ */

export type WireAuthUser = {
  id: string
  nickname: string
  vip_level: number
  kyc_level: 'NONE' | 'PENDING' | 'VERIFIED'
}

export type WireAuthSession = {
  access_token: string
  expires_in: number
  requires_2fa: boolean
  user: WireAuthUser
}

export function toWireAuthUser(user: AuthUser): WireAuthUser {
  return {
    id: user.id,
    nickname: user.nickname,
    vip_level: user.level,
    kyc_level: KYC_TO_WIRE[user.kycStatus],
  }
}

export function fromWireAuthUser(wire: WireAuthUser): AuthUser {
  return {
    id: wire.id,
    nickname: wire.nickname,
    level: wire.vip_level,
    kycStatus: KYC_FROM_WIRE[wire.kyc_level] ?? 'none',
  }
}

export function fromWireAuthSession(wire: WireAuthSession): AuthSession {
  return {
    accessToken: wire.access_token,
    expiresInSec: wire.expires_in,
    requires2fa: wire.requires_2fa,
    user: fromWireAuthUser(wire.user),
  }
}

export function toWireAuthSession(session: AuthSession): WireAuthSession {
  return {
    access_token: session.accessToken,
    expires_in: session.expiresInSec,
    requires_2fa: session.requires2fa,
    user: toWireAuthUser(session.user),
  }
}

/* ============ 网关实际契约（/v1，W01）============ */
// 以下类型对应 bcgame 网关已实现的响应形状；未在网关实现的 09 契约端点
// 仍使用上面的 09 映射（仅 mock/msw 使用）。

export type WireGatewaySession = {
  access_token: string
  refresh_token?: string
  token_type?: string
  expires_in: number
  user: { id: string; tenant_id: string }
}

/** 网关登录只返回 user id，昵称由调用方用登录名补齐；等级/实名等字段暂无来源。 */
export function fromWireGatewaySession(
  wire: Omit<WireGatewaySession, 'user'> & { user_id?: string; user?: WireGatewaySession['user'] },
  fallbackNickname: string,
): AuthSession {
  return {
    accessToken: wire.access_token,
    refreshToken: wire.refresh_token,
    expiresInSec: wire.expires_in,
    requires2fa: false,
    user: {
      id: wire.user?.id ?? wire.user_id ?? '',
      nickname: fallbackNickname,
      level: 0,
      kycStatus: 'none',
    },
  }
}

export type WireGatewayWallet = {
  currency: Currency
  scale?: number
  available_minor: number
  frozen_minor: number
  pending_minor: number
  bonus_locked_minor: number
  wagering_required_minor?: number
  wagering_accrued_minor?: number
}

export function fromWireGatewayWallet(wire: WireGatewayWallet): WalletSummary {
  return {
    currency: wire.currency,
    availableMinor: wire.available_minor,
    lockedMinor: wire.frozen_minor,
    pendingMinor: wire.pending_minor,
    bonusMinor: wire.bonus_locked_minor,
    ...(wire.wagering_required_minor === undefined ? {} : { wagerRequiredMinor: wire.wagering_required_minor }),
    ...(wire.wagering_accrued_minor === undefined ? {} : { wagerDoneMinor: wire.wagering_accrued_minor }),
  }
}

export type WireGatewayProfile = {
  id: string
  tenant_id: string
  username: string
  status: number
  kyc_level: number
  vip_level: number
  locale: string
  currency: Currency
  registered_at: string
  phone_masked?: string
  email_masked?: string
  vip?: number
}

/** kyc_level 为 0-3 的等级；≥2 视为已实名。 */
function kycFromLevel(level: number): KycStatus {
  if (level >= 2) return 'verified'
  if (level >= 1) return 'pending'
  return 'none'
}

export function fromWireGatewayProfile(wire: WireGatewayProfile): ProfileSummary {
  return {
    userId: wire.id,
    nickname: wire.username,
    level: wire.vip_level,
    currency: wire.currency,
    kycStatus: kycFromLevel(wire.kyc_level),
    // 网关暂未提供积分与注单数，保持 0 直到契约补齐。
    vipPoints: 0,
    betsCount: 0,
    createdAtMs: fromWireTime(wire.registered_at) ?? 0,
    ...(wire.phone_masked === undefined ? {} : { phoneMasked: wire.phone_masked }),
    ...(wire.email_masked === undefined ? {} : { emailMasked: wire.email_masked }),
    ...(wire.vip === undefined ? {} : { vip: wire.vip }),
  }
}

/* ============ 网关账户 / 钱包扩展（W18 §3.1）============ */

export type WireGatewayOrderStatus =
  | 'PENDING'
  | 'PAID'
  | 'REVIEWING'
  | 'APPROVED'
  | 'PAYING'
  | 'SUCCESS'
  | 'FAILED'
  | 'REFUNDED'
  | 'REJECTED'
  | 'CANCELLED'

const ORDER_STATUS_FROM_WIRE: Record<WireGatewayOrderStatus, OrderStatus> = {
  PENDING: 'pending',
  PAID: 'paid',
  REVIEWING: 'reviewing',
  APPROVED: 'approved',
  PAYING: 'paying',
  SUCCESS: 'success',
  FAILED: 'failed',
  REFUNDED: 'refunded',
  REJECTED: 'rejected',
  CANCELLED: 'cancelled',
}

function fromWireOrderStatus(value: string): OrderStatus {
  return ORDER_STATUS_FROM_WIRE[value.toUpperCase() as WireGatewayOrderStatus] ?? 'pending'
}

export type WireGatewayDepositOrder = {
  order_id: string
  channel_id: string
  amount_minor: number
  currency: Currency
  status: WireGatewayOrderStatus | string
  created_at?: string
}

export type WireGatewayWithdrawalOrder = {
  order_id: string
  payee_id: string
  amount_minor: number
  fee_minor?: number
  currency: Currency
  status: WireGatewayOrderStatus | string
  created_at?: string
}

export function toWireDepositOrder(order: DepositOrder): WireGatewayDepositOrder {
  return {
    order_id: order.id,
    channel_id: order.channelId,
    amount_minor: order.amountMinor,
    currency: order.currency,
    status: order.status.toUpperCase(),
    created_at: toWireTime(order.createdAtMs),
  }
}

export function fromWireDepositOrder(wire: WireGatewayDepositOrder): DepositOrder {
  return {
    id: wire.order_id,
    channelId: wire.channel_id,
    amountMinor: wire.amount_minor,
    currency: wire.currency,
    status: fromWireOrderStatus(wire.status),
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
  }
}

/** POST /deposits 建单响应（openapi CreateDepositData）：链上收款三字段为可选。 */
export type WireCreateDepositData = {
  order_id: string
  status: string
  status_text: string
  amount_minor: number
  currency: string
  pay_address?: string
  chain?: string
  pay_amount_minor?: number
}

// H5 的 Currency 联合不含网关的 USD 钱包；回显未知币种时不透出，UI 回退 CNY 展示。
const DEPOSIT_WIRE_CURRENCIES = new Set<Currency>(['CNY', 'USDT', 'BTC'])

export function fromWireCreateDepositData(wire: WireCreateDepositData): DepositOrderResult {
  const currency = DEPOSIT_WIRE_CURRENCIES.has(wire.currency as Currency)
    ? (wire.currency as Currency)
    : undefined
  return {
    ok: true,
    orderId: wire.order_id,
    // 网关暂不返回支付链接：真实支付由通道回调驱动，页面展示订单号即可。
    status: 'pending',
    ...(wire.pay_address === undefined ? {} : { payAddress: wire.pay_address }),
    // 契约上 chain 为 const trc20；未知网络值不透出，UI 因而不会误标收款网络。
    ...(wire.chain === 'trc20' ? { chain: wire.chain as DepositChain } : {}),
    ...(wire.pay_amount_minor === undefined ? {} : { payAmountMinor: wire.pay_amount_minor }),
    ...(currency === undefined ? {} : { currency }),
  }
}

export function toWireWithdrawalOrder(order: WithdrawalOrder): WireGatewayWithdrawalOrder {
  return {
    order_id: order.id,
    payee_id: order.payeeId,
    amount_minor: order.amountMinor,
    fee_minor: order.feeMinor,
    currency: order.currency,
    status: order.status.toUpperCase(),
    created_at: toWireTime(order.createdAtMs),
  }
}

export function fromWireWithdrawalOrder(wire: WireGatewayWithdrawalOrder): WithdrawalOrder {
  return {
    id: wire.order_id,
    payeeId: wire.payee_id,
    amountMinor: wire.amount_minor,
    feeMinor: wire.fee_minor ?? 0,
    currency: wire.currency,
    status: fromWireOrderStatus(wire.status),
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
  }
}

export type WireGatewayPayee = {
  id: string
  name: string
  account_masked?: string
  method: PayeeMethod | Uppercase<PayeeMethod>
  verified?: boolean
  created_at?: string
}

export function toWirePayee(payee: Payee): WireGatewayPayee {
  return {
    id: payee.id,
    name: payee.name,
    account_masked: payee.accountMasked,
    method: payee.method.toUpperCase() as Uppercase<PayeeMethod>,
    verified: payee.verified,
    created_at: toWireTime(payee.createdAtMs),
  }
}

export function fromWirePayee(wire: WireGatewayPayee): Payee {
  return {
    id: wire.id,
    name: wire.name,
    accountMasked: wire.account_masked ?? '',
    method: wire.method.toLowerCase() as PayeeMethod,
    verified: wire.verified ?? false,
    createdAtMs: fromWireTime(wire.created_at) ?? 0,
  }
}

export function toWireCreatePayee(input: CreatePayeeInput): {
  name: string
  account_no: string
  method: PayeeMethod
} {
  return { name: input.name, account_no: input.accountNo, method: input.method }
}

export type WireGatewayKycStatus = {
  status: KycReviewStatus | Uppercase<KycReviewStatus>
  level?: number
  document_type?: KycDocumentType
  document_number_masked?: string
  name?: string
  rejection_reason?: string
  updated_at?: string
}

const KYC_REVIEW_FROM_WIRE: Record<Uppercase<KycReviewStatus>, KycReviewStatus> = {
  NONE: 'none',
  PENDING: 'pending',
  VERIFIED: 'verified',
  REJECTED: 'rejected',
}

export function fromWireKycStatus(wire: WireGatewayKycStatus): KycStatusResponse {
  return {
    status: KYC_REVIEW_FROM_WIRE[wire.status.toUpperCase() as Uppercase<KycReviewStatus>] ?? 'none',
    ...(wire.level === undefined ? {} : { level: wire.level }),
    ...(wire.document_type === undefined ? {} : { documentType: wire.document_type }),
    ...(wire.document_number_masked === undefined
      ? {}
      : { documentNumberMasked: wire.document_number_masked }),
    ...(wire.name === undefined ? {} : { name: wire.name }),
    ...(wire.rejection_reason === undefined ? {} : { rejectionReason: wire.rejection_reason }),
    ...(wire.updated_at === undefined ? {} : { updatedAtMs: fromWireTime(wire.updated_at) ?? 0 }),
  }
}

export function toWireKycSubmit(input: KycSubmitInput): {
  level: number
  document_type: KycDocumentType
  document_number: string
  name: string
  front_file_id: string
  back_file_id: string
  selfie_file_id: string
} {
  return {
    level: input.level,
    document_type: input.documentType,
    document_number: input.documentNumber,
    name: input.name,
    front_file_id: input.frontFileId,
    back_file_id: input.backFileId,
    selfie_file_id: input.selfieFileId,
  }
}

export type WireGatewayTwoFaStatus = { enabled: boolean }

export function toWireTwoFaStatus(status: TwoFaStatus): WireGatewayTwoFaStatus {
  return { enabled: status.enabled }
}

export function fromWireTwoFaStatus(wire: WireGatewayTwoFaStatus): TwoFaStatus {
  return { enabled: wire.enabled }
}

export type WireGatewayEnroll2fa = { secret: string; otpauth_uri: string }

export function toWireEnroll2fa(result: Enroll2faResult): WireGatewayEnroll2fa {
  return { secret: result.secret, otpauth_uri: result.otpauthUri }
}

export function fromWireEnroll2fa(wire: WireGatewayEnroll2fa): Enroll2faResult {
  return { secret: wire.secret, otpauthUri: wire.otpauth_uri }
}

export type WireGatewayKycUpload = { file_id: string }

export function fromWireKycUpload(wire: WireGatewayKycUpload): { fileId: string } {
  return { fileId: wire.file_id }
}

/** msw 用：按网关形状下发会话（昵称等字段网关不下发，登录时由客户端补齐）。 */
export function toWireSession(session: AuthSession, tenantID = 't1'): WireGatewaySession {
  return {
    access_token: session.accessToken,
    token_type: 'Bearer',
    expires_in: session.expiresInSec,
    user: { id: session.user.id, tenant_id: tenantID },
  }
}

/* ============ 负责任博彩（网关 /v1/rg/*，CMP-020~028）============ */
// 网关 JSON 为 snake_case + RFC3339；金额 minor 整数、时长秒。status 用 pending
// （非 pending_limits）；立即生效的 setLimit 响应省略 change。

export type WireResponsibleLimit = { kind: number; period: number; value: number; remaining: number | null }

export type WireResponsiblePending = {
  id: string
  kind: number
  period: number
  value: number | null
  effective_at: string
}

export type WireResponsibleRestriction = {
  id: string
  kind: number
  starts_at: string
  ends_at: string | null
  reason: string
}

export type WireResponsibleUsage = {
  deposits: number
  wagers: number
  net_minor: number
  loss_minor: number
  session_seconds: number
  daily_seconds: number
}

export type WireResponsibleReminder = { id: string; kind: string; created_at: string }

export type WireHelpResource = { label: string; url?: string; phone?: string }

export type WireResponsibleStatus = {
  currency: string
  restrictions: WireResponsibleRestriction[]
  limits: WireResponsibleLimit[]
  pending: WireResponsiblePending[]
  usage: WireResponsibleUsage
  reminders: WireResponsibleReminder[]
  marketing_blocked: boolean
  help: WireHelpResource[]
}

export type WireResponsiblePeriodStats = {
  deposits: number
  wagers: number
  net_minor: number
  loss_minor: number
}

export type WireResponsibleStats = {
  day: WireResponsiblePeriodStats
  week: WireResponsiblePeriodStats
  month: WireResponsiblePeriodStats
}

export type WireSetLimitResult = { pending: boolean; change?: WireResponsiblePending }

export function toWireResponsibleLimit(limit: ResponsibleLimit): WireResponsibleLimit {
  return { kind: limit.kind, period: limit.period, value: limit.value, remaining: limit.remaining }
}

export function fromWireResponsibleLimit(wire: WireResponsibleLimit): ResponsibleLimit {
  return {
    kind: wire.kind as ResponsibleLimitKind,
    period: wire.period as ResponsibleLimitPeriod,
    value: wire.value,
    remaining: wire.remaining ?? null,
  }
}

export function toWireResponsiblePending(pending: ResponsiblePending): WireResponsiblePending {
  return {
    id: pending.id,
    kind: pending.kind,
    period: pending.period,
    value: pending.value,
    effective_at: toWireTime(pending.effectiveAtMs),
  }
}

export function fromWireResponsiblePending(wire: WireResponsiblePending): ResponsiblePending {
  return {
    id: wire.id,
    kind: wire.kind,
    period: wire.period,
    value: wire.value,
    effectiveAtMs: fromWireTime(wire.effective_at) ?? 0,
  }
}

export function toWireResponsibleRestriction(restriction: ResponsibleRestriction): WireResponsibleRestriction {
  return {
    id: restriction.id,
    kind: restriction.kind,
    starts_at: toWireTime(restriction.startsAtMs),
    ends_at: restriction.endsAtMs === null ? null : toWireTime(restriction.endsAtMs),
    reason: restriction.reason,
  }
}

export function fromWireResponsibleRestriction(wire: WireResponsibleRestriction): ResponsibleRestriction {
  return {
    id: wire.id,
    kind: wire.kind as ResponsibleRestrictionKind,
    startsAtMs: fromWireTime(wire.starts_at) ?? 0,
    endsAtMs: fromWireTime(wire.ends_at),
    reason: wire.reason,
  }
}

export function toWireResponsibleUsage(usage: ResponsibleUsage): WireResponsibleUsage {
  return {
    deposits: usage.depositsMinor,
    wagers: usage.wagersMinor,
    net_minor: usage.netMinor,
    loss_minor: usage.lossMinor,
    session_seconds: usage.sessionSeconds,
    daily_seconds: usage.dailySeconds,
  }
}

export function fromWireResponsibleUsage(wire: WireResponsibleUsage): ResponsibleUsage {
  return {
    depositsMinor: wire.deposits,
    wagersMinor: wire.wagers,
    netMinor: wire.net_minor,
    lossMinor: wire.loss_minor,
    sessionSeconds: wire.session_seconds,
    dailySeconds: wire.daily_seconds,
  }
}

export function toWireResponsibleReminder(reminder: ResponsibleReminder): WireResponsibleReminder {
  return { id: reminder.id, kind: reminder.kind, created_at: toWireTime(reminder.createdAtMs) }
}

export function fromWireResponsibleReminder(wire: WireResponsibleReminder): ResponsibleReminder {
  return { id: wire.id, kind: wire.kind, createdAtMs: fromWireTime(wire.created_at) ?? 0 }
}

export function toWireHelpResource(resource: HelpResource): WireHelpResource {
  return {
    label: resource.label,
    ...(resource.url === undefined ? {} : { url: resource.url }),
    ...(resource.phone === undefined ? {} : { phone: resource.phone }),
  }
}

export function fromWireHelpResource(wire: WireHelpResource): HelpResource {
  return {
    label: wire.label,
    ...(wire.url === undefined ? {} : { url: wire.url }),
    ...(wire.phone === undefined ? {} : { phone: wire.phone }),
  }
}

export function toWireResponsibleStatus(status: ResponsibleStatus): WireResponsibleStatus {
  return {
    currency: status.currency,
    restrictions: status.restrictions.map(toWireResponsibleRestriction),
    limits: status.limits.map(toWireResponsibleLimit),
    pending: status.pending.map(toWireResponsiblePending),
    usage: toWireResponsibleUsage(status.usage),
    reminders: status.reminders.map(toWireResponsibleReminder),
    marketing_blocked: status.marketingBlocked,
    help: status.help.map(toWireHelpResource),
  }
}

export function fromWireResponsibleStatus(wire: WireResponsibleStatus): ResponsibleStatus {
  return {
    currency: wire.currency,
    restrictions: wire.restrictions.map(fromWireResponsibleRestriction),
    limits: wire.limits.map(fromWireResponsibleLimit),
    pending: wire.pending.map(fromWireResponsiblePending),
    usage: fromWireResponsibleUsage(wire.usage),
    reminders: wire.reminders.map(fromWireResponsibleReminder),
    marketingBlocked: wire.marketing_blocked,
    help: wire.help.map(fromWireHelpResource),
  }
}

export function toWireResponsiblePeriodStats(stats: ResponsiblePeriodStats): WireResponsiblePeriodStats {
  return {
    deposits: stats.depositsMinor,
    wagers: stats.wagersMinor,
    net_minor: stats.netMinor,
    loss_minor: stats.lossMinor,
  }
}

export function fromWireResponsiblePeriodStats(wire: WireResponsiblePeriodStats): ResponsiblePeriodStats {
  return {
    depositsMinor: wire.deposits,
    wagersMinor: wire.wagers,
    netMinor: wire.net_minor,
    lossMinor: wire.loss_minor,
  }
}

export function toWireResponsibleStats(stats: ResponsibleStats): WireResponsibleStats {
  return {
    day: toWireResponsiblePeriodStats(stats.day),
    week: toWireResponsiblePeriodStats(stats.week),
    month: toWireResponsiblePeriodStats(stats.month),
  }
}

export function fromWireResponsibleStats(wire: WireResponsibleStats): ResponsibleStats {
  return {
    day: fromWireResponsiblePeriodStats(wire.day),
    week: fromWireResponsiblePeriodStats(wire.week),
    month: fromWireResponsiblePeriodStats(wire.month),
  }
}

/** setLimit 请求体：网关 DisallowUnknownFields，只发送这四个字段。 */
export function toWireSetLimitInput(input: SetLimitInput): {
  currency: string
  kind: number
  period: number
  value: number | null
} {
  return { currency: input.currency, kind: input.kind, period: input.period, value: input.value }
}

export function fromWireSetLimitResult(wire: WireSetLimitResult): SetLimitResult {
  return {
    pending: wire.pending,
    ...(wire.change === undefined ? {} : { change: fromWireResponsiblePending(wire.change) }),
  }
}

export function toWireSetLimitResult(result: SetLimitResult): WireSetLimitResult {
  return {
    pending: result.pending,
    ...(result.change === undefined ? {} : { change: toWireResponsiblePending(result.change) }),
  }
}
