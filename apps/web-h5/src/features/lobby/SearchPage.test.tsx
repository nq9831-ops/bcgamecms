import { fireEvent, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import SearchPage from './SearchPage'

describe('SearchPage（游戏搜索）', () => {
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
