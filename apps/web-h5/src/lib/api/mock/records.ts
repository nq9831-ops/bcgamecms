// 「示例数据」投注记录：注单列表 / 注单详情。第二波仅替换本文件内容，函数签名不变。
// 10 条注单覆盖 won / lost / pending / void，跨 3 个日期，市场覆盖庄 / 闲 / 和（03 §5.6）。
import { serverNow } from '../../time/serverTime'
import type { BetsFilter, ListBetsParams, Page } from '../contract'
import type { BetMarket, BetRecord, BetStatus, Currency } from '../types'
import { mockResolve } from './delay'
import { slicePage } from './pagination'

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

// 同一模块内取一次基准，保证各条注单的相对时间稳定。
const NOW = serverNow()

export const MOCK_BETS: BetRecord[] = [
  {
    id: 'B-20261128-0923',
    tableId: 't-baccarat-c3',
    tableName: '幸运百家乐 C3',
    gameName: '幸运百家乐',
    roundId: 'R-20261128-0923',
    market: 'tie',
    odds: '7.90',
    stakeMinor: 5_000,
    payoutMinor: 0,
    currency: 'CNY',
    status: 'pending',
    createdAtMs: NOW - 2 * MINUTE,
    settledAtMs: null,
  },
  {
    id: 'B-20261128-0918',
    tableId: 't-baccarat-a1',
    tableName: '极速百家乐 A1',
    gameName: '极速百家乐',
    roundId: 'R-20261128-0918',
    market: 'banker',
    odds: '1.95',
    stakeMinor: 20_000,
    payoutMinor: 39_000,
    currency: 'CNY',
    status: 'won',
    createdAtMs: NOW - 15 * MINUTE,
    settledAtMs: NOW - 12 * MINUTE,
  },
  {
    id: 'B-20261128-0907',
    tableId: 't-dragon-tiger-a1',
    tableName: '龙虎斗 A1',
    gameName: '龙虎斗',
    roundId: 'R-20261128-0907',
    market: 'player',
    odds: '1.98',
    stakeMinor: 10_000,
    payoutMinor: 0,
    currency: 'CNY',
    status: 'lost',
    createdAtMs: NOW - 42 * MINUTE,
    settledAtMs: NOW - 40 * MINUTE,
  },
  {
    id: 'B-20261128-0851',
    tableId: 't-baccarat-b2',
    tableName: '经典百家乐 B2',
    gameName: '经典百家乐',
    roundId: 'R-20261128-0851',
    market: 'banker',
    odds: '2.00',
    stakeMinor: 2_500,
    payoutMinor: 5_000,
    currency: 'CNY',
    status: 'won',
    createdAtMs: NOW - 3 * HOUR,
    settledAtMs: NOW - 3 * HOUR + 2 * MINUTE,
  },
  {
    id: 'B-20261128-0826',
    tableId: 't-baccarat-a1',
    tableName: '极速百家乐 A1',
    gameName: '极速百家乐',
    roundId: 'R-20261128-0826',
    market: 'tie',
    odds: '8.00',
    stakeMinor: 8_000,
    payoutMinor: 0,
    currency: 'CNY',
    status: 'lost',
    createdAtMs: NOW - 5 * HOUR,
    settledAtMs: NOW - 5 * HOUR + 2 * MINUTE,
  },
  {
    id: 'B-20261127-0742',
    tableId: 't-baccarat-c3',
    tableName: '幸运百家乐 C3',
    gameName: '幸运百家乐',
    roundId: 'R-20261127-0742',
    market: 'banker',
    odds: '1.95',
    stakeMinor: 15_000,
    payoutMinor: 0,
    currency: 'CNY',
    status: 'pending',
    createdAtMs: NOW - DAY - HOUR,
    settledAtMs: null,
  },
  {
    id: 'B-20261127-0718',
    tableId: 't-baccarat-b2',
    tableName: '经典百家乐 B2',
    gameName: '经典百家乐',
    roundId: 'R-20261127-0718',
    market: 'player',
    odds: '2.05',
    stakeMinor: 30_000,
    payoutMinor: 61_500,
    currency: 'CNY',
    status: 'won',
    createdAtMs: NOW - DAY - 2 * HOUR,
    settledAtMs: NOW - DAY - 2 * HOUR + MINUTE,
  },
  {
    id: 'B-20261127-0655',
    tableId: 't-dragon-tiger-a1',
    tableName: '龙虎斗 A1',
    gameName: '龙虎斗',
    roundId: 'R-20261127-0655',
    market: 'tie',
    odds: '8.50',
    stakeMinor: 3_000,
    payoutMinor: 3_000,
    currency: 'CNY',
    status: 'void',
    createdAtMs: NOW - DAY - 3 * HOUR,
    settledAtMs: NOW - DAY - 3 * HOUR + MINUTE,
  },
  {
    id: 'B-20261126-0631',
    tableId: 't-baccarat-a1',
    tableName: '极速百家乐 A1',
    gameName: '极速百家乐',
    roundId: 'R-20261126-0631',
    market: 'banker',
    odds: '1.95',
    stakeMinor: 50_000,
    payoutMinor: 0,
    currency: 'CNY',
    status: 'lost',
    createdAtMs: NOW - 2 * DAY - 4 * HOUR,
    settledAtMs: NOW - 2 * DAY - 4 * HOUR + MINUTE,
  },
  {
    id: 'B-20261126-0609',
    tableId: 't-baccarat-b2',
    tableName: '经典百家乐 B2',
    gameName: '经典百家乐',
    roundId: 'R-20261126-0609',
    market: 'player',
    odds: '1.98',
    stakeMinor: 12_000,
    payoutMinor: 12_000,
    currency: 'CNY',
    status: 'void',
    createdAtMs: NOW - 2 * DAY - 5 * HOUR,
    settledAtMs: NOW - 2 * DAY - 5 * HOUR + MINUTE,
  },
]

export function listBets(params: ListBetsParams = {}): Promise<Page<BetRecord>> {
  const filter = params.status ?? 'all'
  const rows = [...PLACED_BETS, ...MOCK_BETS]
    .filter((bet) => matchesFilter(bet.status, filter))
    .filter((bet) => params.fromMs === undefined || bet.createdAtMs >= params.fromMs)
    .sort((a, b) => b.createdAtMs - a.createdAtMs)
  const page = slicePage(rows, params)
  return mockResolve({
    items: page.items.map((item) => ({ ...item })),
    nextCursor: page.nextCursor,
    hasMore: page.hasMore,
  })
}

/** 新下单的注单：首次查询仍为 pending，查询到第 2 次时按赔率结算（模拟回合结果回推）。 */
const PLACED_BETS: BetRecord[] = []
const PLACED_POLLS = new Map<string, number>()
export const PLACED_BET_SETTLE_AFTER_POLLS = 2

export type RegisterPlacedBetInput = {
  betId: string
  tableId: string
  tableName: string
  gameName: string
  roundId: string
  market: BetMarket
  odds: string
  stakeMinor: number
  currency: Currency
}

/** 供 mock/game.placeBet 登记新注单，使记录页/轮询能查到。 */
export function registerPlacedBet(input: RegisterPlacedBetInput): void {
  PLACED_BETS.unshift({
    id: input.betId,
    tableId: input.tableId,
    tableName: input.tableName,
    gameName: input.gameName,
    roundId: input.roundId,
    market: input.market,
    odds: input.odds,
    stakeMinor: input.stakeMinor,
    payoutMinor: 0,
    currency: input.currency,
    status: 'pending',
    createdAtMs: serverNow(),
    settledAtMs: null,
  })
}

/** 测试隔离：清空新下单注单与轮询计数。 */
export function resetPlacedBets(): void {
  PLACED_BETS.length = 0
  PLACED_POLLS.clear()
}

function matchesFilter(status: BetStatus, filter: BetsFilter): boolean {
  if (filter === 'all') return true
  if (filter === 'pending') return status === 'pending'
  if (filter === 'settled') return status === 'won' || status === 'lost'
  return status === 'void'
}

/** 模拟回合结果派发：赔率 ≥ 2.00 判赢（闲/和），否则判输。 */
function settle(bet: BetRecord): void {
  const odds = Number.parseFloat(bet.odds)
  const won = Number.isFinite(odds) && odds >= 2
  bet.status = won ? 'won' : 'lost'
  bet.payoutMinor = won ? Math.round(bet.stakeMinor * odds) : 0
  bet.settledAtMs = serverNow()
}

export function getBet(id: string): Promise<BetRecord | null> {
  const placed = PLACED_BETS.find((item) => item.id === id)
  if (placed) {
    const polls = (PLACED_POLLS.get(id) ?? 0) + 1
    PLACED_POLLS.set(id, polls)
    if (placed.status === 'pending' && polls >= PLACED_BET_SETTLE_AFTER_POLLS) {
      settle(placed)
    }
    return mockResolve({ ...placed })
  }
  const bet = MOCK_BETS.find((item) => item.id === id)
  return mockResolve(bet ? { ...bet } : null)
}
