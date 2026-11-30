import { act, cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import SearchPage from './SearchPage'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('SearchPage（游戏搜索）', () => {
  it('输入立即更新，查询在约 250ms 后触发', async () => {
    vi.useFakeTimers()
    const search = vi.spyOn(api.lobby, 'searchGames').mockResolvedValue([])
    renderWithProviders(<SearchPage />, { route: '/search' })
    const input = screen.getByRole('searchbox', { name: t('lobby.search') }) as HTMLInputElement

    fireEvent.change(input, { target: { value: '百家乐' } })
    expect(input.value).toBe('百家乐')
    await act(async () => {})
    expect(search).not.toHaveBeenCalled()

    await act(async () => { vi.advanceTimersByTime(249) })
    expect(search).not.toHaveBeenCalled()
    await act(async () => { vi.advanceTimersByTime(1) })
    expect(search).toHaveBeenCalledTimes(1)
    expect(search).toHaveBeenCalledWith('百家乐', expect.any(AbortSignal))
  })

  it('连续输入重置防抖，只查询最终关键词', async () => {
    vi.useFakeTimers()
    const search = vi.spyOn(api.lobby, 'searchGames').mockResolvedValue([])
    renderWithProviders(<SearchPage />, { route: '/search' })
    const input = screen.getByRole('searchbox', { name: t('lobby.search') })

    fireEvent.change(input, { target: { value: '百家' } })
    await act(async () => { vi.advanceTimersByTime(200) })
    fireEvent.change(input, { target: { value: '百家乐' } })
    await act(async () => { vi.advanceTimersByTime(249) })
    expect(search).not.toHaveBeenCalled()

    await act(async () => { vi.advanceTimersByTime(1) })
    expect(search).toHaveBeenCalledTimes(1)
    expect(search).toHaveBeenCalledWith('百家乐', expect.any(AbortSignal))
  })

  it('输入关键词过滤结果，无结果时展示搜索空态', async () => {
    renderWithProviders(<SearchPage />, { route: '/search' })

    const input = screen.getByRole('searchbox', { name: t('lobby.search') })
    fireEvent.change(input, { target: { value: '百家乐' } })

    expect(await screen.findByText('极速百家乐')).toBeInTheDocument()
    expect(screen.queryByText('深海捕鱼')).not.toBeInTheDocument()

    fireEvent.change(input, { target: { value: '不存在的游戏' } })
    expect(await screen.findByText(t('lobby.searchEmpty'))).toBeInTheDocument()
  })
})
