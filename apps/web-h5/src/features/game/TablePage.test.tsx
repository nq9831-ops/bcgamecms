import { fireEvent, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it } from 'vitest'
import { Route, Routes } from 'react-router-dom'
import { AppLayout } from '../../app/layout/AppLayout'
import { t } from '../../lib/i18n'
import { useBetSlip } from '../betslip/store'
import { renderWithProviders } from '../../test/render'
import TablePage from './TablePage'

function renderTablePage(route = '/table/baccarat-01') {
  return renderWithProviders(
    <Routes>
      <Route element={<AppLayout />}>
        <Route path="/table/:id" element={<TablePage />} />
      </Route>
    </Routes>,
    { route },
  )
}

describe('TablePage（真人桌台）', () => {
  beforeEach(() => {
    useBetSlip.getState().clear()
    useBetSlip.getState().setLocked(false)
  })

  it('渲染赔率，点击投注项后注单 Dock 出现', async () => {
    renderTablePage()

    const bankerButton = await screen.findByRole('button', { name: '庄 1.95' })
    expect(screen.getByRole('button', { name: '闲 2.05' })).toBeInTheDocument()

    fireEvent.click(bankerButton)

    expect(await screen.findByText(t('bet.selectedCount', { count: 1 }))).toBeInTheDocument()
    expect(useBetSlip.getState().selections).toHaveLength(1)
    expect(useBetSlip.getState().selections[0]?.id).toBe('baccarat-01:banker')
    expect(bankerButton).toHaveAttribute('aria-pressed', 'true')
  })
})
