// 「示例数据」代理中心：概览 / 下级 / 业绩报表。第二波仅替换本文件内容，函数签名不变。
import { serverNow } from '../../time/serverTime'
import type { AgentReportItem, AgentSummary, Downline } from '../types'
import { mockResolve } from './delay'

const DAY = 86_400_000

const SUMMARY: AgentSummary = {
  code: 'AG88231',
  level: 2,
  downlineCount: 18,
  commissionMinor: 168_000,
  monthBetMinor: 31_100_000,
  monthCommissionMinor: 326_500,
  currency: 'CNY',
}

export const MOCK_DOWNLINES: Downline[] = [
  {
    id: 'd-100238',
    nickname: '阿豪',
    level: 1,
    joinedAtMs: serverNow() - 5 * DAY,
    monthBetMinor: 12_400_000,
    monthCommissionMinor: 124_000,
    currency: 'CNY',
  },
  {
    id: 'd-100241',
    nickname: 'LuckyLee',
    level: 1,
    joinedAtMs: serverNow() - 12 * DAY,
    monthBetMinor: 8_600_000,
    monthCommissionMinor: 86_000,
    currency: 'CNY',
  },
  {
    id: 'd-100255',
    nickname: '小北',
    level: 1,
    joinedAtMs: serverNow() - 23 * DAY,
    monthBetMinor: 5_200_000,
    monthCommissionMinor: 52_000,
    currency: 'CNY',
  },
  {
    id: 'd-100260',
    nickname: 'Kevin',
    level: 2,
    joinedAtMs: serverNow() - 41 * DAY,
    monthBetMinor: 3_100_000,
    monthCommissionMinor: 46_500,
    currency: 'CNY',
  },
  {
    id: 'd-100271',
    nickname: '安然',
    level: 1,
    joinedAtMs: serverNow() - 58 * DAY,
    monthBetMinor: 1_800_000,
    monthCommissionMinor: 18_000,
    currency: 'CNY',
  },
]

const REPORT_BASE: Array<{ date: string; betCount: number; betMinor: number }> = [
  { date: '2026-11-28', betCount: 86, betMinor: 2_640_000 },
  { date: '2026-11-27', betCount: 102, betMinor: 3_180_000 },
  { date: '2026-11-26', betCount: 74, betMinor: 2_050_000 },
  { date: '2026-11-25', betCount: 91, betMinor: 2_860_000 },
  { date: '2026-11-24', betCount: 58, betMinor: 1_420_000 },
  { date: '2026-11-23', betCount: 120, betMinor: 3_920_000 },
  { date: '2026-11-22', betCount: 97, betMinor: 3_010_000 },
]

export const MOCK_AGENT_REPORT: AgentReportItem[] = REPORT_BASE.map((item) => ({
  ...item,
  commissionMinor: Math.round(item.betMinor * 0.01),
  currency: 'CNY',
}))

export function getSummary(): Promise<AgentSummary> {
  return mockResolve({ ...SUMMARY })
}

export function listDownlines(): Promise<Downline[]> {
  return mockResolve(MOCK_DOWNLINES.map((item) => ({ ...item })))
}

export function listReport(params: { days?: number } = {}): Promise<AgentReportItem[]> {
  const days = params.days ?? MOCK_AGENT_REPORT.length
  return mockResolve(MOCK_AGENT_REPORT.slice(0, days).map((item) => ({ ...item })))
}
