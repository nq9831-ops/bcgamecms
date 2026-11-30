import { describe, expect, it } from 'vitest'
import { MOCK_GAMES, listGamePage, listGames, listRecentGames } from './lobby'
import { getGame, MOCK_TABLES } from './game'

const W11_GAME_IDS = [
  'speed-baccarat',
  'classic-baccarat',
  'lucky-baccarat',
  'dragon-tiger',
  'aviator',
  'fruit-machine',
  'lucky-racing',
  'texas-holdem',
  'football-live',
  'deep-sea-fishing',
] as const

describe('W11 lobby seed alignment', () => {
  it('先按分类过滤再游标分页，且 legacy listGames 仍返回完整列表', async () => {
    expect(listGamePage).toBeTypeOf('function')
    const first = await listGamePage({ categoryId: 'cat-live', limit: 2 })
    expect(first.items.map((game) => game.id)).toEqual(['speed-baccarat', 'classic-baccarat'])
    expect(first.hasMore).toBe(true)
    expect(first.nextCursor).toBe('2')

    const second = await listGamePage({ categoryId: 'cat-live', cursor: first.nextCursor, limit: 2 })
    expect(second.items.map((game) => game.id)).toEqual(['lucky-baccarat', 'dragon-tiger'])
    expect(second.hasMore).toBe(false)
    expect(second.nextCursor).toBeNull()
    expect(await listGames({ categoryId: 'cat-live' })).toHaveLength(4)
  })

  it('uses the ten unprefixed game IDs and /games/<id>/cover.webp paths', async () => {
    expect(MOCK_GAMES.map((game) => game.id)).toEqual(W11_GAME_IDS)
    for (const game of await listGames()) {
      expect(game.coverUrl).toBe(`/games/${game.id}/cover.webp`)
      expect(await getGame(game.id)).toEqual(game)
    }
    expect(await getGame('g-speed-baccarat')).toBeNull()
  })

  it('recent games and table game references use the same IDs', async () => {
    const recent = await listRecentGames()
    expect(recent.map((game) => game.id)).toEqual([
      'speed-baccarat',
      'dragon-tiger',
      'aviator',
      'fruit-machine',
    ])
    for (const table of MOCK_TABLES) {
      expect(W11_GAME_IDS).toContain(table.gameId as (typeof W11_GAME_IDS)[number])
    }
  })
})
