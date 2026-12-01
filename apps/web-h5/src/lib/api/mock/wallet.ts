// 「示例数据」钱包：余额 / 流水 / 充值通道 / 提现方式 / 下单。第二波仅替换本文件内容，函数签名不变。
import { serverNow } from '../../time/serverTime'
import type { ListOrdersParams, ListTransactionsParams, Page } from '../contract'
import type {
  DepositChannel,
  DepositOrder,
  DepositOrderInput,
  DepositOrderResult,
  Payee,
  PayeeVerification,
  TxItem,
  WalletSummary,
  WithdrawInput,
  WithdrawalOrder,
  WithdrawMethod,
  WithdrawResult,
} from '../types'
import { mockResolve } from './delay'
import { slicePage } from './pagination'
import * as payeesMock from './payees'
import * as securityMock from './security'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

const SUMMARY_SEED: WalletSummary = {
  currency: 'CNY',
  availableMinor: 123_456,
  lockedMinor: 20_000,
  pendingMinor: 12_345,
  bonusMinor: 5_000,
  wagerRequiredMinor: 2_000,
  wagerDoneMinor: 500,
}

let SUMMARY: WalletSummary = { ...SUMMARY_SEED }

const DEPOSIT_ORDERS = new Map<string, DepositOrder>()
const WITHDRAWAL_ORDERS = new Map<string, WithdrawalOrder>()
let depositOrderSequence = 0
let withdrawalOrderSequence = 0

/** 与网关 legacyCollectionCode 一致的 USDT TRC20 自收款通道 id。 */
export const TRC20_COLLECTION_CHANNEL_ID = 'usdt_trc20'

let trc20CollectionAddress: string | null = null

/** 模拟“就绪即发地址”的开关：配置收款地址后建单才返回链上字段。 */
export function setTrc20CollectionAddress(address: string | null): void {
  trc20CollectionAddress = address
}

export function getTrc20CollectionAddress(): string | null {
  return trc20CollectionAddress
}

export type WithdrawalComplianceCode =
  | 'KYC_REQUIRED'
  | 'TOTP_REQUIRED'
  | 'WAGERING_UNFULFILLED'
  | 'LIMIT_EXCEEDED'
  | 'TOO_FREQUENT'
  | 'RISK_DENIED'
  | 'RISK_REVIEW'

const WITHDRAWAL_COMPLIANCE_MESSAGES: Record<WithdrawalComplianceCode, string> = {
  KYC_REQUIRED: 'wallet.withdraw.error.kycRequired',
  TOTP_REQUIRED: 'auth.error.totpRequired',
  WAGERING_UNFULFILLED: 'wallet.withdraw.error.wageringUnfulfilled',
  LIMIT_EXCEEDED: 'wallet.withdraw.error.limitExceeded',
  TOO_FREQUENT: 'wallet.withdraw.error.tooFrequent',
  RISK_DENIED: 'wallet.withdraw.error.riskDenied',
  RISK_REVIEW: 'wallet.withdraw.error.riskReview',
}

let withdrawalComplianceFailure: WithdrawalComplianceCode | null = null

export function seedWithdrawalComplianceFailure(code: WithdrawalComplianceCode): void {
  withdrawalComplianceFailure = code
}

// 以当天零点为锚生成跨 3 天的示例流水，保证「今日/昨日/更早」分组在任何时刻运行都成立。
const NOW = serverNow()
const START_OF_TODAY_MS = new Date(NOW).setHours(0, 0, 0, 0)
const todayAgo = (minutes: number) =>
  Math.max(START_OF_TODAY_MS + MINUTE, NOW - minutes * MINUTE)
const yesterdayAt = (hour: number, minute: number) =>
  START_OF_TODAY_MS - DAY + hour * HOUR + minute * MINUTE
const earlierAt = (daysAgo: number, hour: number, minute: number) =>
  START_OF_TODAY_MS - daysAgo * DAY + hour * HOUR + minute * MINUTE

export const MOCK_TRANSACTIONS: TxItem[] = [
  {
    id: 'tx-20261128-0931',
    type: 'win',
    amountMinor: 39_806,
    balanceAfterMinor: 123_456,
    currency: 'CNY',
    status: 'success',
    memo: '极速百家乐 A1 · 庄 1.95',
    createdAtMs: todayAgo(12),
  },
  {
    id: 'tx-20261128-0918',
    type: 'bet',
    amountMinor: -20_000,
    balanceAfterMinor: 83_650,
    currency: 'CNY',
    status: 'success',
    memo: '极速百家乐 A1 · 庄 1.95',
    createdAtMs: todayAgo(15),
  },
  {
    id: 'tx-20261128-0742',
    type: 'deposit',
    amountMinor: 50_000,
    balanceAfterMinor: 103_650,
    currency: 'CNY',
    status: 'success',
    memo: '银行卡快捷充值',
    createdAtMs: todayAgo(180),
  },
  {
    id: 'tx-20261128-0610',
    type: 'commission',
    amountMinor: 12_800,
    balanceAfterMinor: 53_650,
    currency: 'CNY',
    status: 'success',
    memo: '代理佣金结算',
    createdAtMs: todayAgo(300),
  },
  {
    id: 'tx-20261127-2210',
    type: 'withdraw',
    amountMinor: -100_000,
    balanceAfterMinor: 40_850,
    currency: 'CNY',
    status: 'pending',
    memo: '提现至银行卡 **** 8842',
    createdAtMs: yesterdayAt(22, 10),
  },
  {
    id: 'tx-20261127-1905',
    type: 'bonus',
    amountMinor: 5_000,
    balanceAfterMinor: 140_850,
    currency: 'CNY',
    status: 'success',
    memo: '周末返水 0.8%',
    createdAtMs: yesterdayAt(19, 5),
  },
  {
    id: 'tx-20261127-1520',
    type: 'bet',
    amountMinor: -15_000,
    balanceAfterMinor: 135_850,
    currency: 'CNY',
    status: 'success',
    memo: '极速百家乐 A2 · 闲 2.05',
    createdAtMs: yesterdayAt(15, 20),
  },
  {
    id: 'tx-20261127-1502',
    type: 'win',
    amountMinor: 29_250,
    balanceAfterMinor: 150_850,
    currency: 'CNY',
    status: 'success',
    memo: '极速百家乐 A2 · 闲 2.05',
    createdAtMs: yesterdayAt(15, 2),
  },
  {
    id: 'tx-20261126-2030',
    type: 'deposit',
    amountMinor: 100_000,
    balanceAfterMinor: 121_600,
    currency: 'CNY',
    status: 'success',
    memo: '支付宝转账充值',
    createdAtMs: earlierAt(2, 20, 30),
  },
  {
    id: 'tx-20261126-1812',
    type: 'withdraw',
    amountMinor: -50_000,
    balanceAfterMinor: 21_600,
    currency: 'CNY',
    status: 'success',
    memo: '提现至支付宝',
    createdAtMs: earlierAt(2, 18, 12),
  },
  {
    id: 'tx-20261126-1200',
    type: 'bonus',
    amountMinor: 3_000,
    balanceAfterMinor: 71_600,
    currency: 'CNY',
    status: 'success',
    memo: '首充赠金',
    createdAtMs: earlierAt(2, 12, 0),
  },
  {
    id: 'tx-20261126-1015',
    type: 'commission',
    amountMinor: 8_600,
    balanceAfterMinor: 68_600,
    currency: 'CNY',
    status: 'success',
    memo: '代理佣金结算',
    createdAtMs: earlierAt(2, 10, 15),
  },
]

// feeBps 为万分比：50 = 0.5%，80 = 0.8%，120 = 1.2%（显示层换算为百分比）。
export const MOCK_DEPOSIT_CHANNELS: DepositChannel[] = [
  {
    id: 'dc-bank-quick',
    name: '银行卡快捷',
    method: 'bank',
    minMinor: 10_000,
    maxMinor: 5_000_000,
    feeBps: 0,
    etaMinutes: 2,
    currency: 'CNY',
  },
  {
    id: 'dc-alipay',
    name: '支付宝转账',
    method: 'alipay',
    minMinor: 10_000,
    maxMinor: 2_000_000,
    feeBps: 50,
    etaMinutes: 5,
    currency: 'CNY',
  },
  {
    id: 'dc-wechat',
    name: '微信支付',
    method: 'wechat',
    minMinor: 50_000,
    maxMinor: 1_000_000,
    feeBps: 80,
    etaMinutes: 5,
    currency: 'CNY',
  },
  {
    id: 'dc-usdt-trc20',
    name: 'USDT · TRC20',
    method: 'usdt',
    minMinor: 10_000,
    maxMinor: 8_000_000,
    feeBps: 120,
    etaMinutes: 3,
    currency: 'USDT',
  },
]

export const MOCK_WITHDRAW_METHODS: WithdrawMethod[] = [
  {
    id: 'wm-bank',
    name: '银行卡',
    method: 'bank',
    minMinor: 20_000,
    maxMinor: 3_000_000,
    feeMinor: 200,
    etaMinutes: 30,
    currency: 'CNY',
  },
  {
    id: 'wm-alipay',
    name: '支付宝',
    method: 'alipay',
    minMinor: 10_000,
    maxMinor: 1_000_000,
    feeMinor: 100,
    etaMinutes: 15,
    currency: 'CNY',
  },
  {
    id: 'wm-wechat',
    name: '微信',
    method: 'wechat',
    minMinor: 10_000,
    maxMinor: 1_000_000,
    feeMinor: 100,
    etaMinutes: 15,
    currency: 'CNY',
  },
  {
    id: 'wm-usdt-trc20',
    name: 'USDT · TRC20',
    method: 'usdt',
    minMinor: 10_000,
    maxMinor: 5_000_000,
    feeMinor: 100,
    etaMinutes: 10,
    currency: 'USDT',
  },
]

export function getSummary(): Promise<WalletSummary> {
  return mockResolve({ ...SUMMARY })
}

export function listTransactions(params: ListTransactionsParams = {}): Promise<Page<TxItem>> {
  const rows = params.type
    ? MOCK_TRANSACTIONS.filter((item) => item.type === params.type)
    : MOCK_TRANSACTIONS
  const page = slicePage(rows, params)
  return mockResolve({
    items: page.items.map((item) => ({ ...item })),
    nextCursor: page.nextCursor,
    hasMore: page.hasMore,
  })
}

export function listDepositChannels(): Promise<DepositChannel[]> {
  return mockResolve(MOCK_DEPOSIT_CHANNELS.map((item) => ({ ...item })))
}

export function listWithdrawMethods(): Promise<WithdrawMethod[]> {
  return mockResolve(MOCK_WITHDRAW_METHODS.map((item) => ({ ...item })))
}

export function listPayees(): Promise<Payee[]> {
  return payeesMock.listPayees()
}

export function createPayee(input: Parameters<typeof payeesMock.createPayee>[0]): Promise<Payee> {
  return payeesMock.createPayee(input)
}

export function deletePayee(id: string): Promise<void> {
  return payeesMock.deletePayee(id)
}

export function submitPayeeVerification(id: string): Promise<{ verificationId: string }> {
  return payeesMock.submitPayeeVerification(id)
}

export function getPayeeVerification(id: string): Promise<PayeeVerification> {
  return payeesMock.getPayeeVerification(id)
}

export function createDepositOrder(input: DepositOrderInput): Promise<DepositOrderResult> {
  // USDT TRC20 自收款通道（网关 legacyCollectionCode）：仅在“已配置收款地址”
  // （就绪暗启动开关打开）时返回链上字段，模拟网关拒发地址前的行为。
  if (input.channelId === TRC20_COLLECTION_CHANNEL_ID) {
    if (!trc20CollectionAddress) {
      return mockResolve({ ok: false, message: 'wallet.deposit.error.chainUnavailable' })
    }
    if (input.amountMinor <= 0) {
      return mockResolve({ ok: false, message: 'wallet.error.amountOutOfRange' })
    }
    depositOrderSequence += 1
    const orderId = `DEP-20261128-${String(depositOrderSequence).padStart(4, '0')}`
    DEPOSIT_ORDERS.set(orderId, {
      id: orderId,
      channelId: input.channelId,
      amountMinor: input.amountMinor,
      currency: 'USDT',
      status: 'pending',
      createdAtMs: serverNow(),
    })
    return mockResolve({
      ok: true,
      orderId,
      status: 'pending',
      payAddress: trc20CollectionAddress,
      chain: 'trc20',
      payAmountMinor: input.amountMinor,
      currency: 'USDT',
    })
  }
  const channel = MOCK_DEPOSIT_CHANNELS.find((item) => item.id === input.channelId)
  if (!channel) {
    return mockResolve({ ok: false, message: 'wallet.error.channelNotFound' })
  }
  if (input.amountMinor < channel.minMinor || input.amountMinor > channel.maxMinor) {
    return mockResolve({ ok: false, message: 'wallet.error.amountOutOfRange' })
  }
  depositOrderSequence += 1
  const orderId = `DEP-20261128-${String(depositOrderSequence).padStart(4, '0')}`
  DEPOSIT_ORDERS.set(orderId, {
    id: orderId,
    channelId: input.channelId,
    amountMinor: input.amountMinor,
    currency: channel.currency,
    status: 'pending',
    createdAtMs: serverNow(),
  })
  return mockResolve({
    ok: true,
    orderId,
    status: 'pending',
    payUrl: `https://pay.example.com/order/${orderId}`,
  })
}

export function listDepositOrders(params: ListOrdersParams = {}): Promise<Page<DepositOrder>> {
  const rows = Array.from(DEPOSIT_ORDERS.values())
    .filter((order) => !params.status || order.status === params.status)
    .sort((a, b) => b.createdAtMs - a.createdAtMs)
  const page = slicePage(rows, params)
  return mockResolve({
    items: page.items.map((order) => ({ ...order })),
    nextCursor: page.nextCursor,
    hasMore: page.hasMore,
  })
}

export function getDepositOrder(orderId: string): Promise<DepositOrder | null> {
  const order = DEPOSIT_ORDERS.get(orderId)
  return mockResolve(order ? { ...order } : null)
}

export function confirmDepositOrder(orderId: string): Promise<DepositOrderResult> {
  const order = DEPOSIT_ORDERS.get(orderId)
  if (!order) {
    return mockResolve({ ok: false, message: 'wallet.error.orderNotFound' })
  }
  if (order.status === 'pending') {
    SUMMARY.availableMinor += order.amountMinor
    order.status = 'paid'
  }
  return mockResolve({
    ok: true,
    orderId,
    status: 'paid',
    balanceAfterMinor: SUMMARY.availableMinor,
  })
}

function methodForPayee(payee: Payee): WithdrawMethod | undefined {
  if (payee.method === 'bank') return MOCK_WITHDRAW_METHODS.find((item) => item.id === 'wm-bank')
  if (payee.method === 'alipay') return MOCK_WITHDRAW_METHODS.find((item) => item.id === 'wm-alipay')
  if (payee.method === 'wechat') return MOCK_WITHDRAW_METHODS.find((item) => item.id === 'wm-wechat')
  return MOCK_WITHDRAW_METHODS.find((item) => item.id === 'wm-usdt-trc20')
}

export async function submitWithdraw(input: WithdrawInput): Promise<WithdrawResult> {
  if (withdrawalComplianceFailure) {
    return { ok: false, message: WITHDRAWAL_COMPLIANCE_MESSAGES[withdrawalComplianceFailure] }
  }
  const { enabled: totpEnabled } = await securityMock.get2faStatus()
  if (totpEnabled) {
    const otpCode = input.otpCode?.trim()
    if (!otpCode) return { ok: false, message: 'auth.error.totpRequired' }
    if (otpCode !== '123456') return { ok: false, message: 'auth.error.invalidCode' }
  }

  const payee = input.payeeId
    ? (await payeesMock.listPayees()).find((item) => item.id === input.payeeId)
    : undefined
  // methodId 仅保留给旧演示提现方式；新流程必须携带真实收款账户 id。
  const method = payee
    ? methodForPayee(payee)
    : input.methodId
      ? MOCK_WITHDRAW_METHODS.find((item) => item.id === input.methodId)
      : undefined
  if (!method || (input.payeeId && !payee)) {
    return { ok: false, message: 'wallet.error.methodNotFound' }
  }
  if (input.amountMinor < method.minMinor || input.amountMinor > method.maxMinor) {
    return { ok: false, message: 'wallet.error.amountOutOfRange' }
  }
  const totalMinor = input.amountMinor + method.feeMinor
  if (totalMinor > SUMMARY.availableMinor) {
    return { ok: false, message: 'wallet.error.insufficient' }
  }

  withdrawalOrderSequence += 1
  const requestId = `WDR-20261128-${String(withdrawalOrderSequence).padStart(4, '0')}`
  WITHDRAWAL_ORDERS.set(requestId, {
    id: requestId,
    payeeId: payee?.id ?? method.id,
    amountMinor: input.amountMinor,
    feeMinor: method.feeMinor,
    currency: method.currency,
    status: 'pending',
    createdAtMs: serverNow(),
  })
  SUMMARY.availableMinor -= totalMinor
  SUMMARY.pendingMinor += input.amountMinor
  return {
    ok: true,
    requestId,
    amountMinor: input.amountMinor,
    feeMinor: method.feeMinor,
    currency: method.currency,
  }
}

export function listWithdrawalOrders(params: ListOrdersParams = {}): Promise<Page<WithdrawalOrder>> {
  const rows = Array.from(WITHDRAWAL_ORDERS.values())
    .filter((order) => !params.status || order.status === params.status)
    .sort((a, b) => b.createdAtMs - a.createdAtMs)
  const page = slicePage(rows, params)
  return mockResolve({
    items: page.items.map((order) => ({ ...order })),
    nextCursor: page.nextCursor,
    hasMore: page.hasMore,
  })
}

export function resetWallet(): void {
  SUMMARY = { ...SUMMARY_SEED }
  DEPOSIT_ORDERS.clear()
  WITHDRAWAL_ORDERS.clear()
  depositOrderSequence = 0
  withdrawalOrderSequence = 0
  withdrawalComplianceFailure = null
  trc20CollectionAddress = null
  payeesMock.resetPayees()
}
