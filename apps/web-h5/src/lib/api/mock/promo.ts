// 「示例数据」活动中心：活动列表 / 领取。第二波仅替换本文件内容，函数签名不变。
// 6 条活动覆盖 6 个 tag（首充/返水/签到/任务/优惠券/邀请），含已领取、已过期与不同进度（03 §5.7）。
import { serverNow } from '../../time/serverTime'
import type { ClaimPromoResult, PromoItem } from '../types'
import { mockResolve } from './delay'

const DAY = 86_400_000

const NOW = serverNow()

const PROMO_SEED: PromoItem[] = [
  {
    id: 'p-first-deposit',
    title: '首存 100% 加赠',
    description: '首次充值即赠等额红利，最高 ¥1,888，1 倍流水即可提现。',
    tag: 'firstDeposit',
    rewardMinor: 188_800,
    currency: 'CNY',
    endsAtMs: NOW + 30 * DAY,
    claimed: false,
    progress: 100,
    requiredMinor: 188_800,
    accruedMinor: 0,
    wageringStatus: 'active',
  },
  {
    id: 'p-checkin',
    title: '连续签到 7 天',
    description: '每日登录签到领取筹码，连续 7 天额外加赠 ¥50。',
    tag: 'checkIn',
    rewardMinor: 5_000,
    currency: 'CNY',
    endsAtMs: NOW + DAY,
    claimed: false,
    progress: 45,
    requiredMinor: 35_000,
    accruedMinor: 15_750,
    wageringStatus: 'active',
  },
  {
    id: 'p-weekend-rebate',
    title: '周末返水 0.8%',
    description: '周六至周日真人桌台流水无条件返水，周一自动到账。',
    tag: 'rebate',
    rewardMinor: 12_000,
    currency: 'CNY',
    endsAtMs: NOW + 2 * DAY,
    claimed: true,
    progress: 100,
    requiredMinor: 12_000,
    accruedMinor: 12_000,
    wageringStatus: 'completed',
  },
  {
    id: 'p-baccarat-task',
    title: '百家乐连赢挑战赛',
    description: '单日连赢 5 局即可瓜分每周 ¥200,000 奖池。',
    tag: 'task',
    rewardMinor: 20_000,
    currency: 'CNY',
    endsAtMs: NOW + 3 * DAY,
    claimed: false,
    progress: 60,
    requiredMinor: 100_000,
    accruedMinor: 60_000,
    wageringStatus: 'active',
  },
  {
    id: 'p-coupon-pack',
    title: '新客优惠券礼包',
    description: '含 3 张 10% 加成券，单笔上限 ¥500。',
    tag: 'coupon',
    rewardMinor: 3_000,
    currency: 'CNY',
    endsAtMs: NOW - DAY,
    claimed: false,
    progress: 80,
    requiredMinor: 30_000,
    accruedMinor: 24_000,
    wageringStatus: 'active',
  },
  {
    id: 'p-invite',
    title: '邀请好友 得 ¥500',
    description: '好友完成首充后，双方各得 ¥500 奖励。',
    tag: 'invite',
    rewardMinor: 50_000,
    currency: 'CNY',
    endsAtMs: NOW + 11 * DAY,
    claimed: false,
    progress: 0,
    requiredMinor: 50_000,
    accruedMinor: 0,
    wageringStatus: 'active',
  },
]

export let MOCK_PROMOS: PromoItem[] = PROMO_SEED.map((item) => ({ ...item }))

export function resetPromos(): void {
  MOCK_PROMOS = PROMO_SEED.map((item) => ({ ...item }))
}

export function listPromos(): Promise<PromoItem[]> {
  return mockResolve(MOCK_PROMOS.map((item) => ({ ...item })))
}

export function claimPromo(id: string): Promise<ClaimPromoResult> {
  const promo = MOCK_PROMOS.find((item) => item.id === id)
  if (!promo) return mockResolve({ ok: false, message: 'promo.error.notFound' })
  if (promo.claimed) return mockResolve({ ok: false, message: 'promo.error.alreadyClaimed' })
  if (promo.endsAtMs < Date.now()) return mockResolve({ ok: false, message: 'promo.error.expired' })
  if (promo.progress < 100) return mockResolve({ ok: false, message: 'promo.error.notCompleted' })
  promo.claimed = true
  promo.accruedMinor = promo.requiredMinor ?? promo.rewardMinor
  promo.wageringStatus =
    promo.requiredMinor === undefined || promo.accruedMinor >= promo.requiredMinor
      ? 'completed'
      : 'active'
  return mockResolve({ ok: true })
}
