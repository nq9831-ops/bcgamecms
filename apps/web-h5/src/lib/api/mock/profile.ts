// 「示例数据」个人中心：账户概览。第二波仅替换本文件内容，函数签名不变。
import { serverNow } from '../../time/serverTime'
import type { ProfileSummary } from '../types'
import { mockResolve } from './delay'

const DAY = 86_400_000

const PROFILE: ProfileSummary = {
  userId: 'U20261128',
  nickname: '幸运玩家88',
  level: 3,
  currency: 'CNY',
  kycStatus: 'verified',
  vipPoints: 420,
  betsCount: 128,
  createdAtMs: serverNow() - 186 * DAY,
}

export function getProfile(): Promise<ProfileSummary> {
  return mockResolve({ ...PROFILE })
}
