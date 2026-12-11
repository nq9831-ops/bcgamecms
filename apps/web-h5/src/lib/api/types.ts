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

/** CMS 内容投放条目（/v1/content/{slot}），payload 为结构化 block JSON。 */
export type DeliveryItem = {
  contentId: string
  type: string
  version: number
  payload: unknown
  priority: number
  weight: number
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

/** 网关建单响应 chain 字段目前仅有 TRC20 自收款（openapi CreateDepositData.chain 为 const）。 */
export type DepositChain = 'trc20'

export type DepositOrderResult = {
  ok: boolean
  orderId?: string
  payUrl?: string
  status?: 'pending' | 'paid'
  balanceAfterMinor?: number
  message?: string
  /** 链上自收款：本单绑定的收款地址（仅就绪的 USDT TRC20 通道返回）。 */
  payAddress?: string
  /** 收款网络；与 payAddress 同时出现，非 trc20 的未知值不透出。 */
  chain?: DepositChain
  /** 链上应付金额（minor），等于下单 amount_minor（USDT 精度为 6 位小数）。 */
  payAmountMinor?: number
  /** 建单响应回显币种，供金额格式化取正确 scale。 */
  currency?: Currency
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

/* ============ 负责任博彩（CMP-020~028，网关 /v1/rg/*） ============ */

/** 限额种类：1 存款 / 2 亏损 / 3 投注（minor）；4 单次时长 / 5 每日时长（秒）。 */
export type ResponsibleLimitKind = 1 | 2 | 3 | 4 | 5

/** 限额周期：1 日 / 2 周 / 3 月 / 4 单次会话。 */
export type ResponsibleLimitPeriod = 1 | 2 | 3 | 4

/** 限制种类：1 冷静期 / 2 自我排除。 */
export type ResponsibleRestrictionKind = 1 | 2

/** 冷静期时长白名单（网关 coolingOffDurations）。 */
export type CoolingOffDuration = '24h' | '7d' | '30d'

/** 自我排除时长白名单（网关 selfExclusionDurations）；permanent 永久。 */
export type SelfExclusionDuration = '6m' | '1y' | 'permanent'

/** 生效限额：金额类为 minor 整数，时长类为秒。remaining 为剩余额度（value - used），
 * 超限为负、恰好用完为 0；null 表示未提供用量快照。 */
export type ResponsibleLimit = {
  kind: ResponsibleLimitKind
  period: ResponsibleLimitPeriod
  value: number
  remaining: number | null
}

/** 待生效限额变更：value 为 null 表示移除限额；effectiveAtMs 为到期毫秒时间戳。 */
export type ResponsiblePending = {
  id: string
  kind: number
  period: number
  value: number | null
  effectiveAtMs: number
}

/** 活跃限制：endsAtMs 为 null 表示永久自我排除。 */
export type ResponsibleRestriction = {
  id: string
  kind: ResponsibleRestrictionKind
  startsAtMs: number
  endsAtMs: number | null
  reason: string
}

/** 当日用量（minor）与在线时长（秒）。 */
export type ResponsibleUsage = {
  depositsMinor: number
  wagersMinor: number
  netMinor: number
  lossMinor: number
  sessionSeconds: number
  dailySeconds: number
}

/** 提醒：kind 为 online_time / loss；createdAtMs 为毫秒时间戳。 */
export type ResponsibleReminder = {
  id: string
  kind: string
  createdAtMs: number
}

/** 求助资源：url 仅 https，phone 在无网页资源时使用。 */
export type HelpResource = {
  label: string
  url?: string
  phone?: string
}

/** 玩家状态快照（网关 Status JSON：pending 而非 pending_limits）。 */
export type ResponsibleStatus = {
  currency: string
  restrictions: ResponsibleRestriction[]
  limits: ResponsibleLimit[]
  pending: ResponsiblePending[]
  usage: ResponsibleUsage
  reminders: ResponsibleReminder[]
  marketingBlocked: boolean
  help: HelpResource[]
}

/** 单周期统计（minor）。 */
export type ResponsiblePeriodStats = {
  depositsMinor: number
  wagersMinor: number
  netMinor: number
  lossMinor: number
}

/** 日/周/月统计（UTC 结算）。 */
export type ResponsibleStats = {
  day: ResponsiblePeriodStats
  week: ResponsiblePeriodStats
  month: ResponsiblePeriodStats
}

/** 设置限额入参：value 为 null 表示移除（按调高处理，进入 pending）。 */
export type SetLimitInput = {
  currency: string
  kind: ResponsibleLimitKind
  period: ResponsibleLimitPeriod
  value: number | null
}

/** 设置限额结果：立即生效 pending=false 且省略 change；待生效携带 change。 */
export type SetLimitResult = {
  pending: boolean
  change?: ResponsiblePending
}
