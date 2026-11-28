// 「示例数据」大厅：轮播 / 分类 / 游戏列表 / 搜索。第二波仅替换本文件内容，函数签名不变。
import type { Banner, Game, GameCategory } from '../types'
import { mockResolve } from './delay'

export const MOCK_CATEGORIES: GameCategory[] = [
  { id: 'cat-live', name: '真人', sort: 1 },
  { id: 'cat-slot', name: '电子', sort: 2 },
  { id: 'cat-lottery', name: '彩票', sort: 3 },
  { id: 'cat-card', name: '棋牌', sort: 4 },
  { id: 'cat-sports', name: '体育', sort: 5 },
  { id: 'cat-fishing', name: '捕鱼', sort: 6 },
]

export const MOCK_BANNERS: Banner[] = [
  {
    id: 'bn-first-deposit',
    title: '首存 100% 加赠，最高 ¥1,888',
    imageUrl: '/banners/first-deposit.webp',
    link: '/promo',
  },
  {
    id: 'bn-baccarat-streak',
    title: '百家乐连赢挑战赛 · 每周 ¥200,000 奖池',
    imageUrl: '/banners/baccarat-streak.webp',
    link: '/promo',
  },
  {
    id: 'bn-weekend-rebate',
    title: '周末返水 0.8%，流水越高返得越多',
    imageUrl: '/banners/weekend-rebate.webp',
    link: '/promo',
  },
]

export const MOCK_GAMES: Game[] = [
  {
    id: 'g-speed-baccarat',
    name: '极速百家乐',
    provider: 'Evolution',
    categoryId: 'cat-live',
    coverUrl: '/covers/speed-baccarat.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'g-classic-baccarat',
    name: '经典百家乐',
    provider: 'Playtech',
    categoryId: 'cat-live',
    coverUrl: '/covers/classic-baccarat.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'g-lucky-baccarat',
    name: '幸运百家乐',
    provider: 'Asia Gaming',
    categoryId: 'cat-live',
    coverUrl: '/covers/lucky-baccarat.webp',
    status: 'online',
    isHot: false,
    isNew: true,
  },
  {
    id: 'g-dragon-tiger',
    name: '龙虎斗',
    provider: 'WM Casino',
    categoryId: 'cat-live',
    coverUrl: '/covers/dragon-tiger.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'g-aviator',
    name: '飞艇',
    provider: 'Spribe',
    categoryId: 'cat-slot',
    coverUrl: '/covers/aviator.webp',
    status: 'online',
    isHot: true,
    isNew: true,
  },
  {
    id: 'g-fruit-machine',
    name: '水果机',
    provider: 'JDB',
    categoryId: 'cat-slot',
    coverUrl: '/covers/fruit-machine.webp',
    status: 'online',
    isHot: false,
    isNew: false,
  },
  {
    id: 'g-lucky-racing',
    name: '幸运赛车',
    provider: '自研',
    categoryId: 'cat-lottery',
    coverUrl: '/covers/lucky-racing.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'g-texas-holdem',
    name: '德州扑克',
    provider: 'Playtech',
    categoryId: 'cat-card',
    coverUrl: '/covers/texas-holdem.webp',
    status: 'maintenance',
    isHot: false,
    isNew: false,
  },
  {
    id: 'g-football-live',
    name: '足球滚球',
    provider: 'IM Sports',
    categoryId: 'cat-sports',
    coverUrl: '/covers/football-live.webp',
    status: 'online',
    isHot: false,
    isNew: true,
  },
  {
    id: 'g-deep-sea-fishing',
    name: '深海捕鱼',
    provider: 'JDB',
    categoryId: 'cat-fishing',
    coverUrl: '/covers/deep-sea-fishing.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
]

/** 最近玩过的游戏（本地偏好，示例固定 4 个）。 */
const RECENT_GAME_IDS = [
  'g-speed-baccarat',
  'g-dragon-tiger',
  'g-aviator',
  'g-fruit-machine',
]

export function getBanners(): Promise<Banner[]> {
  return mockResolve(MOCK_BANNERS.map((banner) => ({ ...banner })))
}

export function listCategories(): Promise<GameCategory[]> {
  return mockResolve(
    [...MOCK_CATEGORIES].sort((a, b) => a.sort - b.sort).map((c) => ({ ...c })),
  )
}

export function listGames(params: { categoryId?: string } = {}): Promise<Game[]> {
  const { categoryId } = params
  const games = categoryId
    ? MOCK_GAMES.filter((item) => item.categoryId === categoryId)
    : MOCK_GAMES
  return mockResolve(games.map((item) => ({ ...item })))
}

export function listRecentGames(): Promise<Game[]> {
  const games: Game[] = []
  for (const id of RECENT_GAME_IDS) {
    const found = MOCK_GAMES.find((item) => item.id === id)
    if (found) games.push({ ...found })
  }
  return mockResolve(games)
}

export function searchGames(keyword: string): Promise<Game[]> {
  const kw = keyword.trim().toLowerCase()
  if (!kw) return mockResolve([])
  const games = MOCK_GAMES.filter(
    (item) =>
      item.name.toLowerCase().includes(kw) || item.provider.toLowerCase().includes(kw),
  )
  return mockResolve(games.map((item) => ({ ...item })))
}
