// 「示例数据」游戏 / 真人桌台 / 投注。第二波仅替换本文件内容，函数签名不变。
import { serverNow } from '../../time/serverTime'
import type {
  Game,
  PlaceBetInput,
  PlaceBetResult,
  RoadmapItem,
  RoadmapResult,
  TableState,
} from '../types'
import { mockResolve } from './delay'
import { MOCK_GAMES } from './lobby'
import { registerPlacedBet } from './records'

/** 近 20 局开奖结果（新局在后），供路单展示。 */
const ROADMAP_RESULTS: RoadmapResult[] = [
  'banker',
  'player',
  'banker',
  'banker',
  'tie',
  'player',
  'player',
  'banker',
  'player',
  'banker',
  'tie',
  'banker',
  'player',
  'banker',
  'player',
  'player',
  'banker',
  'tie',
  'player',
  'banker',
]

function buildRoadmap(prefix: string, count = 10): RoadmapItem[] {
  return ROADMAP_RESULTS.slice(-count).map((result, index) => ({
    roundId: `${prefix}-${8700 + index}`,
    result,
    atMs: serverNow() - (count - index) * 45_000,
  }))
}

/** 百家乐主桌：游戏详情「立即游戏」固定进入该桌台。 */
export const PRIMARY_TABLE_ID = 'baccarat-01'

export const MOCK_TABLES: TableState[] = [
  {
    id: PRIMARY_TABLE_ID,
    gameId: 'g-speed-baccarat',
    name: '极速百家乐 01',
    status: 'open',
    roundId: 'R-20261128-0891',
    countdownMs: 12_000,
    limitMinMinor: 1_000,
    limitMaxMinor: 5_000_000,
    currency: 'CNY',
    odds: {
      banker: '1.95',
      player: '2.05',
      tie: '8.00',
      bankerPair: '11.00',
      playerPair: '11.00',
    },
    roadmap: buildRoadmap('01', 20),
  },
  {
    id: 't-baccarat-a1',
    gameId: 'g-speed-baccarat',
    name: '极速百家乐 A1',
    status: 'open',
    roundId: 'R-20261128-0871',
    countdownMs: 12_000,
    limitMinMinor: 1_000,
    limitMaxMinor: 5_000_000,
    currency: 'CNY',
    odds: {
      banker: '1.95',
      player: '2.05',
      tie: '8.00',
      bankerPair: '11.00',
      playerPair: '11.00',
    },
    roadmap: buildRoadmap('A1', 10),
  },
  {
    id: 't-baccarat-b2',
    gameId: 'g-classic-baccarat',
    name: '经典百家乐 B2',
    status: 'locked',
    roundId: 'R-20261128-0872',
    countdownMs: 0,
    limitMinMinor: 2_000,
    limitMaxMinor: 10_000_000,
    currency: 'CNY',
    odds: {
      banker: '1.94',
      player: '2.06',
      tie: '8.10',
      bankerPair: '11.00',
      playerPair: '11.00',
    },
    roadmap: buildRoadmap('B2', 10),
  },
  {
    id: 't-baccarat-c3',
    gameId: 'g-lucky-baccarat',
    name: '幸运百家乐 C3',
    status: 'open',
    roundId: 'R-20261128-0873',
    countdownMs: 28_000,
    limitMinMinor: 500,
    limitMaxMinor: 2_000_000,
    currency: 'CNY',
    odds: {
      banker: '1.96',
      player: '2.04',
      tie: '7.90',
      bankerPair: '10.50',
      playerPair: '10.50',
    },
    roadmap: buildRoadmap('C3', 10),
  },
  {
    id: 't-dragon-tiger-a1',
    gameId: 'g-dragon-tiger',
    name: '龙虎斗 A1',
    status: 'open',
    roundId: 'R-20261128-0874',
    countdownMs: 8_000,
    limitMinMinor: 1_000,
    limitMaxMinor: 3_000_000,
    currency: 'CNY',
    odds: {
      banker: '1.98',
      player: '1.98',
      tie: '8.50',
      bankerPair: '11.00',
      playerPair: '11.00',
    },
    roadmap: buildRoadmap('DT', 10),
  },
]

export function getGame(id: string): Promise<Game | null> {
  const game = MOCK_GAMES.find((item) => item.id === id)
  return mockResolve(game ? { ...game } : null)
}

export function getTable(id: string): Promise<TableState | null> {
  const table = MOCK_TABLES.find((item) => item.id === id)
  if (!table) return mockResolve(null)
  return mockResolve({
    ...table,
    odds: { ...table.odds },
    roadmap: table.roadmap.map((cell) => ({ ...cell })),
  })
}

export function placeBet(input: PlaceBetInput): Promise<PlaceBetResult> {
  const table = MOCK_TABLES.find((item) => item.id === input.tableId)
  if (!table) {
    return mockResolve({ ok: false, message: 'game.error.tableNotFound' })
  }
  if (table.status !== 'open') {
    return mockResolve({ ok: false, message: 'game.error.tableLocked' })
  }
  if (input.stakeMinor > table.limitMaxMinor) {
    return mockResolve({ ok: false, message: 'bet.error.limit' })
  }
  if (input.stakeMinor < table.limitMinMinor) {
    return mockResolve({ ok: false, message: 'game.error.stakeOutOfRange' })
  }
  const betId = `B-${serverNow()}`
  const game = MOCK_GAMES.find((item) => item.id === table.gameId)
  // 登记为 pending 注单：轮询 getBet 时按模拟回合结果结算，记录页也能看到。
  registerPlacedBet({
    betId,
    tableId: table.id,
    tableName: table.name,
    gameName: game?.name ?? table.name,
    roundId: input.roundId || table.roundId,
    market: input.market,
    odds: table.odds[input.market],
    stakeMinor: input.stakeMinor,
    currency: input.currency,
  })
  return mockResolve({ ok: true, betId })
}
