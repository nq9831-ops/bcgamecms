// 已提交注单的结果跟踪（任务书交付物 3）：内存态，刷新后由记录页兜底。
import { create } from 'zustand'
import type { BetMarket, Currency } from '../../lib/api/types'

export type TrackedBetStatus = 'tracking' | 'won' | 'lost' | 'void' | 'timeout' | 'not_found'

export type TrackedBet = {
  betId: string
  tableName?: string
  market: BetMarket
  odds: string
  stakeMinor: number
  currency: Currency
  status: TrackedBetStatus
  payoutMinor?: number
  createdAt: number
}

/** 同时跟踪上限：超出后丢弃最旧的，避免 Dock 常驻过多。 */
export const MAX_TRACKED_BETS = 3

export type TrackBetInput = Omit<TrackedBet, 'status' | 'createdAt'>

type BetResultState = {
  tracked: TrackedBet[]
  track: (input: TrackBetInput) => void
  updateTracked: (
    betId: string,
    patch: Partial<Pick<TrackedBet, 'status' | 'payoutMinor'>>,
  ) => void
  removeTracked: (betId: string) => void
  clearTracked: () => void
}

export const useBetResults = create<BetResultState>()((set) => ({
  tracked: [],
  track: (input) =>
    set((state) => {
      if (state.tracked.some((item) => item.betId === input.betId)) return state
      const next: TrackedBet = { ...input, status: 'tracking', createdAt: Date.now() }
      return { tracked: [...state.tracked, next].slice(-MAX_TRACKED_BETS) }
    }),
  updateTracked: (betId, patch) =>
    set((state) => ({
      tracked: state.tracked.map((item) =>
        item.betId === betId ? { ...item, ...patch } : item,
      ),
    })),
  removeTracked: (betId) =>
    set((state) => ({ tracked: state.tracked.filter((item) => item.betId !== betId) })),
  clearTracked: () => set({ tracked: [] }),
}))
