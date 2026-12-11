// 「示例数据」大厅：轮播 / 分类 / 游戏列表 / 搜索。第二波仅替换本文件内容，函数签名不变。
import type { Banner, DeliveryItem, Game, GameCategory } from '../types'
import { mockResolve } from './delay'
import { slicePage } from './pagination'

export const MOCK_CATEGORIES: GameCategory[] = [
  { id: 'cat-live', name: '真人', sort: 1 },
  { id: 'cat-slot', name: '电子', sort: 2 },
  { id: 'cat-card', name: '棋牌', sort: 3 },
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
    id: 'speed-baccarat',
    name: '极速百家乐',
    provider: 'Evolution',
    categoryId: 'cat-live',
    coverUrl: '/games/speed-baccarat/cover.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'classic-baccarat',
    name: '经典百家乐',
    provider: 'Playtech',
    categoryId: 'cat-live',
    coverUrl: '/games/classic-baccarat/cover.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'lucky-baccarat',
    name: '幸运百家乐',
    provider: 'Asia Gaming',
    categoryId: 'cat-live',
    coverUrl: '/games/lucky-baccarat/cover.webp',
    status: 'online',
    isHot: false,
    isNew: true,
  },
  {
    id: 'dragon-tiger',
    name: '龙虎斗',
    provider: 'WM Casino',
    categoryId: 'cat-live',
    coverUrl: '/games/dragon-tiger/cover.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'aviator',
    name: '飞艇',
    provider: 'Spribe',
    categoryId: 'cat-slot',
    coverUrl: '/games/aviator/cover.webp',
    status: 'online',
    isHot: true,
    isNew: true,
  },
  {
    id: 'fruit-machine',
    name: '水果机',
    provider: 'JDB',
    categoryId: 'cat-slot',
    coverUrl: '/games/fruit-machine/cover.webp',
    status: 'online',
    isHot: false,
    isNew: false,
  },
  {
    id: 'lucky-racing',
    name: '幸运赛车',
    provider: '自研',
    categoryId: 'cat-card',
    coverUrl: '/games/lucky-racing/cover.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
  {
    id: 'texas-holdem',
    name: '德州扑克',
    provider: 'Playtech',
    categoryId: 'cat-card',
    coverUrl: '/games/texas-holdem/cover.webp',
    status: 'maintenance',
    isHot: false,
    isNew: false,
  },
  {
    id: 'football-live',
    name: '足球滚球',
    provider: 'IM Sports',
    categoryId: 'cat-card',
    coverUrl: '/games/football-live/cover.webp',
    status: 'online',
    isHot: false,
    isNew: true,
  },
  {
    id: 'deep-sea-fishing',
    name: '深海捕鱼',
    provider: 'JDB',
    categoryId: 'cat-card',
    coverUrl: '/games/deep-sea-fishing/cover.webp',
    status: 'online',
    isHot: true,
    isNew: false,
  },
]

/** 最近玩过的游戏（本地偏好，示例固定 4 个）。 */
const RECENT_GAME_IDS = [
  'speed-baccarat',
  'dragon-tiger',
  'aviator',
  'fruit-machine',
]

export function getBanners(): Promise<Banner[]> {
  return mockResolve(MOCK_BANNERS.map((banner) => ({ ...banner })))
}

/** 灰度路由的 CMS 投放形态：block payload + 原始投放字段。 */
export const MOCK_CMS_BANNERS: DeliveryItem[] = MOCK_BANNERS.map((banner, index) => ({
  contentId: banner.id,
  type: 'banner',
  version: 1,
  payload: {
    blocks: [
      { type: 'text', value: banner.title },
      { type: 'image', url: banner.imageUrl },
      { type: 'button', url: banner.link },
    ],
  },
  priority: 100 - index,
  weight: 100,
}))

export function getCmsBanners(): Promise<DeliveryItem[]> {
  return mockResolve(MOCK_CMS_BANNERS.map((item) => ({ ...item })))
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

export function listGamePage(params: {
  categoryId?: string
  search?: string
  cursor?: string | null
  limit?: number
} = {}) {
  const keyword = params.search?.trim().toLowerCase() ?? ''
  const games = MOCK_GAMES.filter((item) => (
    (params.categoryId === undefined || item.categoryId === params.categoryId)
    && (keyword === '' || item.name.toLowerCase().includes(keyword) || item.provider.toLowerCase().includes(keyword))
  ))
  return mockResolve(slicePage(games, params))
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
