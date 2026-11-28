// 注单（BetSlip）全局状态：跨页面共享（03 §5.4）。
import { create } from 'zustand'
import type { BetMarket, Currency } from '../../lib/api/types'
import { formatMoney } from '../../lib/money/formatMoney'

/** 单注上限兜底（¥50,000）：未携带桌台限额的选择按此校验。 */
export const DEFAULT_MAX_STAKE_MINOR = 5_000_000

export type BetSelection = {
  /** `${tableId}:${market}`，同一投注项只保留一条。 */
  id: string
  /** 单次投注意图的稳定标识；重试必须复用。 */
  idempotencyKey: string
  market: BetMarket
  odds: string
  stakeMinor: number
  /** 提交注单所需的桌台上下文（由桌台页写入，允许历史选择缺省）。 */
  tableId?: string
  tableName?: string
  gameId?: string
  roundId?: string
  currency?: Currency
  limitMaxMinor?: number
}

type BetSelectionInput = Omit<BetSelection, 'idempotencyKey'> & {
  idempotencyKey?: string
}

function createIdempotencyKey(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  return `bet-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}-${Math.random().toString(36).slice(2)}`
}

type BetSlipState = {
  selections: BetSelection[]
  /** 桌台封盘/临近封盘时锁定提交（由桌台页写入，离开页面复位）。 */
  locked: boolean
  add: (selection: BetSelectionInput) => void
  remove: (id: string) => void
  clear: () => void
  setStake: (id: string, stakeMinor: number) => void
  setLocked: (locked: boolean) => void
}

export const useBetSlip = create<BetSlipState>()((set) => ({
  selections: [],
  locked: false,
  add: (selection) =>
    set((state) => {
      const existing = state.selections.find((item) => item.id === selection.id)
      const next = {
        ...selection,
        idempotencyKey:
          selection.idempotencyKey ?? existing?.idempotencyKey ?? createIdempotencyKey(),
      }
      return {
        selections: existing
          ? state.selections.map((item) => (item.id === selection.id ? next : item))
          : [...state.selections, next],
      }
    }),
  remove: (id) =>
    set((state) => ({
      selections: state.selections.filter((item) => item.id !== id),
    })),
  clear: () => set({ selections: [] }),
  setStake: (id, stakeMinor) =>
    set((state) => ({
      selections: state.selections.map((item) =>
        item.id === id
          ? { ...item, stakeMinor: Math.max(0, Math.round(stakeMinor)) }
          : item,
      ),
    })),
  setLocked: (locked) => set({ locked }),
}))

/** 合计投注额（整数分）。 */
export function useBetSlipTotal(): number {
  return useBetSlip((state) => state.selections.reduce((sum, item) => sum + item.stakeMinor, 0))
}

/** 合计投注额（已格式化；多币种在第二波按 selection 扩展）。 */
export function useBetSlipTotalLabel(currency = 'CNY'): string {
  return formatMoney(useBetSlipTotal(), currency)
}

/** 预计可赢 = Σ stake × odds − stake（整数分）。 */
export function potentialWinMinor(selections: BetSelection[]): number {
  return selections.reduce((sum, item) => {
    const odds = Number.parseFloat(item.odds)
    if (!Number.isFinite(odds)) return sum
    return sum + Math.round(item.stakeMinor * (odds - 1))
  }, 0)
}
