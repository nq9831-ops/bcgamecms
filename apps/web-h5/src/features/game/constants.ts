// 游戏 / 真人桌台常量（03 §5.2–§5.4）。禁止在页面内散落魔法字符串。
import type { BetMarket } from '../../lib/api/types'

/** 游戏详情「立即游戏」固定进入的桌台。 */
export const BACCARAT_TABLE_ID = 'baccarat-01'

/** 百家乐投注项展示顺序（庄 / 闲 / 和 / 庄对 / 闲对）。 */
export const TABLE_MARKETS: readonly BetMarket[] = [
  'banker',
  'player',
  'tie',
  'bankerPair',
  'playerPair',
]

/** 筹码面额（元 → 分）：10 / 50 / 100 / 500。 */
export const CHIP_AMOUNTS_MINOR: readonly number[] = [1_000, 5_000, 10_000, 50_000]

/** 新选择的默认注额（¥10，即百家乐桌台最低限红）。 */
export const DEFAULT_CHIP_MINOR = 1_000

/** 路单最多展示最近 30 格。 */
export const ROADMAP_MAX_CELLS = 30
