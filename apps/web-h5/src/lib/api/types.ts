// 数据层类型契约（03 §12.3）。金额一律为整数最小货币单位（分），时间一律为毫秒时间戳。
// 第二波接入真实接口时保持这些类型与函数签名不变。

export type Currency = 'CNY' | 'USDT' | 'BTC'

export type GameStatus = 'online' | 'maintenance'

export type Game = {
  id: string
  name: string
  provider: string
  categoryId: string
  coverUrl: string
  status: GameStatus
  isHot: boolean
  isNew: boolean
}

export type Banner = {
  id: string
  title: string
  imageUrl: string
  link: string
}

export type GameCategory = {
  id: string
  name: string
  sort: number
}

/** 投注项：庄 / 闲 / 和 / 庄对 / 闲对（与 BetSlip 共用）。 */
export type BetMarket = 'banker' | 'player' | 'tie' | 'bankerPair' | 'playerPair'

export type TableStatus = 'open' | 'locked' | 'maintenance'

export type RoadmapResult = 'banker' | 'player' | 'tie'

export type RoadmapItem = {
  roundId: string
  result: RoadmapResult
  atMs: number
}

export type TableOdds = Record<BetMarket, string>

export type TableState = {
  id: string
  gameId: string
  name: string
  status: TableStatus
  roundId: string
  /** 服务端当前时间，用于校准本地时钟。 */
  serverTimeMs: number
  /** 服务端封盘时间；倒计时与下单校验都以它为准。 */
  closesAtMs: number
  /** 距封盘剩余毫秒（以 serverNow 为基准，禁止用设备本地时间）。 */
  countdownMs: number
  limitMinMinor: number
  limitMaxMinor: number
  currency: Currency
  odds: TableOdds
  roadmap: RoadmapItem[]
}

export type WalletSummary = {
  currency: Currency
  availableMinor: number
  lockedMinor: number
  pendingMinor: number
  bonusMinor: number
  wagerRequiredMinor?: number
  wagerDoneMinor?: number
}

export type TxType = 'deposit' | 'withdraw' | 'bet' | 'win' | 'bonus' | 'commission'

export type TxStatus = 'success' | 'pending' | 'failed'

export type TxItem = {
  id: string
  type: TxType
  amountMinor: number
  balanceAfterMinor: number
  currency: Currency
  status: TxStatus
  memo: string
  createdAtMs: number
}

export type DepositMethod = 'bank' | 'alipay' | 'wechat' | 'usdt'

export type DepositChannel = {
  id: string
  name: string
  method: DepositMethod
  minMinor: number
  maxMinor: number
  /** 手续费率（万分比，0 表示免费）。 */
  feeBps: number
  etaMinutes: number
  currency: Currency
}

export type WithdrawMethod = {
  id: string
  name: string
  method: PayeeMethod
  minMinor: number
  maxMinor: number
  feeMinor: number
  etaMinutes: number
  currency: Currency
}

export type OrderStatus =
  | 'pending'
  | 'paid'
  | 'reviewing'
  | 'approved'
  | 'paying'
  | 'success'
  | 'failed'
  | 'refunded'
  | 'rejected'
  | 'cancelled'

export type DepositOrder = {
  id: string
  channelId: string
  amountMinor: number
  currency: Currency
  status: OrderStatus
  createdAtMs: number
}

export type WithdrawalOrder = {
  id: string
  payeeId: string
  amountMinor: number
  feeMinor: number
  currency: Currency
  status: OrderStatus
  createdAtMs: number
}

export type PayeeMethod = 'bank' | 'alipay' | 'wechat' | 'usdt'

export type Payee = {
  id: string
  name: string
  accountMasked: string
  method: PayeeMethod
  verified: boolean
  verificationStatus?: number
  createdAtMs: number
}

export type PayeeVerification = {
  id?: string
  payeeId: string
  status: number
  submittedAtMs?: number
  reviewedAtMs?: number
  rejectCode?: string
}

export type CreatePayeeInput = {
  name: string
  accountNo: string
  method: PayeeMethod
}

export type BetStatus = 'pending' | 'won' | 'lost' | 'void'

export type BetRecord = {
  id: string
  tableId: string
  tableName: string
  gameName: string
  roundId: string
  market: BetMarket
  odds: string
  stakeMinor: number
  payoutMinor: number
  currency: Currency
  status: BetStatus
  createdAtMs: number
  settledAtMs: number | null
}

export type PromoItem = {
  id: string
  title: string
  description: string
  tag: string
  rewardMinor: number
  currency: Currency
  endsAtMs: number
  claimed: boolean
  /** 进度百分比 0–100。 */
  progress: number
  requiredMinor?: number
  accruedMinor?: number
  wageringStatus?: 'active' | 'completed'
}

export type KycStatus = 'none' | 'pending' | 'verified'

export type KycReviewStatus = 'none' | 'pending' | 'verified' | 'rejected'

export type KycDocumentKind = 'front' | 'back' | 'selfie'

export type KycDocumentType = 'id_card' | 'passport' | 'driver_license'

export type KycStatusResponse = {
  status: KycReviewStatus
  level?: number
  documentType?: KycDocumentType
  documentNumberMasked?: string
  name?: string
  rejectionReason?: string
  updatedAtMs?: number
}

export type KycSubmitInput = {
  level: number
  documentType: KycDocumentType
  documentNumber: string
  name: string
  frontFileId: string
  backFileId: string
  selfieFileId: string
}

export type TwoFaStatus = {
  enabled: boolean
}

export type Enroll2faResult = {
  secret: string
  otpauthUri: string
}

export type ProfileSummary = {
  userId: string
  nickname: string
  level: number
  currency: Currency
  kycStatus: KycStatus
  vipPoints: number
  betsCount: number
  createdAtMs: number
  phoneMasked?: string
  emailMasked?: string
  vip?: number
}

export type AgentSummary = {
  code: string
  level: number
  downlineCount: number
  commissionMinor: number
  monthBetMinor: number
  monthCommissionMinor: number
  currency: Currency
}

export type Downline = {
  id: string
  nickname: string
  level: number
  joinedAtMs: number
  monthBetMinor: number
  monthCommissionMinor: number
  currency: Currency
}

export type AgentReportItem = {
  date: string
  betCount: number
  betMinor: number
  commissionMinor: number
  currency: Currency
}

/* ============ 动作入参 / 结果（ok 形态便于 UI 分支） ============ */

export type PlaceBetInput = {
  tableId: string
  roundId: string
  /** 网关下单必需；桌台页写入，历史选择缺省时报错。 */
  gameId?: string
  market: BetMarket
  /** 下注时的盘口赔率（网关 string 小数）。 */
  odds?: string
  stakeMinor: number
  currency: Currency
  idempotencyKey: string
}

export type PlaceBetResult = {
  ok: boolean
  betId?: string
  status?: BetStatus
  /** 失败时为 i18n key（由 UI 用 t() 翻译），不是展示文案。 */
  message?: string
}

export type DepositOrderInput = {
  channelId: string
  amountMinor: number
}

/** 同一提交意图失败重试时应复用幂等键，避免重复建单。 */
export type IdempotentRequestOptions = {
  idempotencyKey?: string
}

export type DepositOrderResult = {
  ok: boolean
  orderId?: string
  payUrl?: string
  status?: 'pending' | 'paid'
  balanceAfterMinor?: number
  message?: string
}

export type WithdrawInput = {
  methodId?: string
  payeeId?: string
  amountMinor: number
  /** 达到 step-up 阈值时提供；每个 TOTP code 只能成功使用一次。 */
  otpCode?: string
}

export type WithdrawResult = {
  ok: boolean
  requestId?: string
  message?: string
  /** 服务端回执：提现单金额/手续费/币种，用于成功页展示。 */
  amountMinor?: number
  feeMinor?: number
  currency?: string
}

export type ClaimPromoResult = {
  ok: boolean
  message?: string
}
