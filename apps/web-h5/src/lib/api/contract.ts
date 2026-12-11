// api.* 的稳定契约（03 §12.3）：页面只依赖本类型，内存 mock 与 HTTP 实现必须同时满足。
// 新增字段优先保持向后兼容；破坏性签名变更需同步两套实现与页面。
import type {
  AgentReportItem,
  AgentSummary,
  Banner,
  BetRecord,
  ClaimPromoResult,
  CoolingOffDuration,
  CreatePayeeInput,
  DepositChannel,
  DepositOrder,
  DepositOrderInput,
  DepositOrderResult,
  DeliveryItem,
  Downline,
  Enroll2faResult,
  Game,
  GameCategory,
  IdempotentRequestOptions,
  KycDocumentKind,
  KycStatus,
  KycStatusResponse,
  KycSubmitInput,
  OrderStatus,
  Payee,
  PayeeVerification,
  PlaceBetInput,
  PlaceBetResult,
  ProfileSummary,
  PromoItem,
  ResponsibleReminder,
  ResponsibleStats,
  ResponsibleStatus,
  SelfExclusionDuration,
  SetLimitInput,
  SetLimitResult,
  TableState,
  TwoFaStatus,
  TxItem,
  TxType,
  WalletSummary,
  WithdrawalOrder,
  WithdrawInput,
  WithdrawMethod,
  WithdrawResult,
} from './types'

/** 游标分页入参（09 §1：cursor/limit，禁止 offset 深翻页）。 */
export type PageParams = {
  cursor?: string | null
  limit?: number
  signal?: AbortSignal
}

/** 游标分页结果：nextCursor 为 null 即没有更多。 */
export type Page<T> = {
  items: T[]
  nextCursor: string | null
  hasMore: boolean
}

/** 注单状态筛选：settled = won|lost（UI 的「已结算」聚合）。 */
export type BetsFilter = 'all' | 'pending' | 'settled' | 'void'

export type ListGamePageParams = PageParams & {
  categoryId?: string
  search?: string
}

export type ListBetsParams = PageParams & {
  status?: BetsFilter
  /** 起始时间（毫秒时间戳，含），对应 UI 的日期筛选。 */
  fromMs?: number
}

export type ListTransactionsParams = PageParams & {
  /** 按流水类型过滤（充值/提现 Tab）。 */
  type?: TxType
}

export type ListOrdersParams = PageParams & {
  status?: OrderStatus
}

export type KycUploadInput = {
  kind: KycDocumentKind
  file: File
}

/* ============ 认证（09 §2.1） ============ */

export type LoginInput = {
  login: string
  password: string
  otpCode?: string
}

export type RegisterInput = {
  login: string
  password: string
  inviteCode?: string
}

export type Verify2faInput = {
  challengeId: string
  code: string
}

export type AuthUser = {
  id: string
  nickname: string
  level: number
  kycStatus: KycStatus
}

export type AuthSession = {
  accessToken: string
  refreshToken?: string
  expiresInSec: number
  requires2fa: boolean
  user: AuthUser
}

/** 动作结果统一 ok 形态；失败时 message 为 i18n key（供 UI t() 翻译）。 */
export type AuthResult = {
  ok: boolean
  session?: AuthSession
  /** 需要继续完成 2FA 时不签发 session。 */
  requires2fa?: boolean
  message?: string
}

export type ApiClient = {
  auth: {
    login: (input: LoginInput) => Promise<AuthResult>
    register: (input: RegisterInput) => Promise<AuthResult>
    verify2fa: (input: Verify2faInput) => Promise<AuthResult>
    logout: () => Promise<void>
    enroll2fa: () => Promise<Enroll2faResult>
    activate2fa: (code: string) => Promise<TwoFaStatus>
    disable2fa: (code: string) => Promise<TwoFaStatus>
    get2faStatus: () => Promise<TwoFaStatus>
  }
  lobby: {
    getBanners: () => Promise<Banner[]>
    /** CMS home.banner 投放源，返回原始投放条目；默认页面仍走 getBanners。 */
    getCmsBanners: () => Promise<DeliveryItem[]>
    listCategories: () => Promise<GameCategory[]>
    listGames: (params?: { categoryId?: string }) => Promise<Game[]>
    listGamePage: (params?: ListGamePageParams) => Promise<Page<Game>>
    listRecentGames: () => Promise<Game[]>
    searchGames: (keyword: string, signal?: AbortSignal) => Promise<Game[]>
  }
  game: {
    getGame: (id: string) => Promise<Game | null>
    getTable: (id: string) => Promise<TableState | null>
    placeBet: (input: PlaceBetInput) => Promise<PlaceBetResult>
  }
  wallet: {
    getSummary: () => Promise<WalletSummary>
    listTransactions: (params?: ListTransactionsParams) => Promise<Page<TxItem>>
    listDepositChannels: () => Promise<DepositChannel[]>
    createDepositOrder: (
      input: DepositOrderInput,
      options?: IdempotentRequestOptions,
    ) => Promise<DepositOrderResult>
    /** 演示用支付确认：真实环境由通道回调确认，HTTP 实现返回不支持。 */
    confirmDepositOrder: (orderId: string) => Promise<DepositOrderResult>
    listWithdrawMethods: () => Promise<WithdrawMethod[]>
    submitWithdraw: (
      input: WithdrawInput,
      options?: IdempotentRequestOptions,
    ) => Promise<WithdrawResult>
    listDepositOrders: (params?: ListOrdersParams) => Promise<Page<DepositOrder>>
    listWithdrawalOrders: (params?: ListOrdersParams) => Promise<Page<WithdrawalOrder>>
    getDepositOrder: (id: string) => Promise<DepositOrder | null>
    listPayees: () => Promise<Payee[]>
    createPayee: (input: CreatePayeeInput) => Promise<Payee>
    deletePayee: (id: string) => Promise<void>
    submitPayeeVerification: (id: string) => Promise<{ verificationId: string }>
    getPayeeVerification: (id: string) => Promise<PayeeVerification>
  }
  kyc: {
    getStatus: () => Promise<KycStatusResponse>
    submit: (input: KycSubmitInput) => Promise<KycStatusResponse>
    uploadDocument: (input: KycUploadInput) => Promise<{ fileId: string }>
  }
  records: {
    listBets: (params?: ListBetsParams) => Promise<Page<BetRecord>>
    getBet: (id: string) => Promise<BetRecord | null>
  }
  promo: {
    listPromos: () => Promise<PromoItem[]>
    claimPromo: (id: string) => Promise<ClaimPromoResult>
  }
  profile: {
    getProfile: () => Promise<ProfileSummary>
  }
  agent: {
    getSummary: () => Promise<AgentSummary>
    listDownlines: () => Promise<Downline[]>
    listReport: (params?: { days?: number }) => Promise<AgentReportItem[]>
  }
  /** 负责任博彩（网关 /v1/rg/*，需登录）。错误以 ApiError 抛出，code 为 RG_*。 */
  responsible: {
    getStatus: (currency?: string) => Promise<ResponsibleStatus>
    getStats: (currency?: string) => Promise<ResponsibleStats>
    setLimit: (input: SetLimitInput) => Promise<SetLimitResult>
    cancelLimitChange: (id: string) => Promise<void>
    startCoolingOff: (duration: CoolingOffDuration) => Promise<void>
    startSelfExclusion: (duration: SelfExclusionDuration) => Promise<void>
    activity: (sessionId: string) => Promise<ResponsibleReminder[]>
    ackReminder: (id: string) => Promise<void>
  }
}
