import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import * as responsibleMock from '../../lib/api/mock/responsible'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { renderWithProviders } from '../../test/render'
import ResponsiblePage from './ResponsiblePage'

const DEPOSIT_DAY_LABEL = t('responsible.limit.valueLabel', {
  kind: t('responsible.kind.1'),
  period: t('responsible.period.1'),
})

beforeEach(() => {
  responsibleMock.resetResponsible()
})

afterEach(() => {
  cleanup()
  responsibleMock.resetResponsible()
  vi.restoreAllMocks()
})

describe('ResponsiblePage', () => {
  it('renders status, limit form, stats and help sections', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    expect(await screen.findByText(t('responsible.status.none'))).toBeInTheDocument()
    expect(screen.getByLabelText(t('responsible.currency'))).toBeInTheDocument()
    expect(screen.getByLabelText(DEPOSIT_DAY_LABEL)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: t('responsible.limit.save') })).toBeInTheDocument()
    expect(screen.getByText(t('responsible.cooling.title'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.exclusion.title'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.stats.title'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.help.title'))).toBeInTheDocument()
  })

  // 币种清单是玩家端权威集合（lib/api/types.ts 的 Currency = CNY | USDT | BTC），
  // 后台 ResponsiblePage 必须提供完全相同的清单。
  it('offers exactly the player currency set CNY/USDT/BTC', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    const select = await screen.findByLabelText(t('responsible.currency'))
    const offered = Array.from(select.querySelectorAll('option')).map((option) => option.getAttribute('value'))
    expect(offered).toEqual(['CNY', 'USDT', 'BTC'])
  })

  it('submits a deposit limit and shows it took effect immediately', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    fireEvent.change(await screen.findByLabelText(t('responsible.currency')), { target: { value: 'USDT' } })
    fireEvent.change(screen.getByLabelText(DEPOSIT_DAY_LABEL), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))

    expect(await screen.findByText(t('responsible.limit.effective'))).toBeInTheDocument()
    const status = await api.responsible.getStatus('USDT')
    expect(status.limits).toContainEqual({ kind: 1, period: 1, value: 1_000_000_000, remaining: 1_000_000_000 })
  })

  it('shows the remaining quota next to the current money limit', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    // CNY scale is 2: input 2000 -> 200_000 minor. Day deposits seeded at
    // 128_000 minor leave 72_000 minor remaining.
    fireEvent.change(await screen.findByLabelText(DEPOSIT_DAY_LABEL), { target: { value: '2000' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))

    expect(await screen.findByText(formatMoney(72_000, 'CNY'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.limit.remaining'), { exact: false })).toBeInTheDocument()
  })

  it('shows an over-limit state when usage exceeds the limit (negative remaining)', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    // 100 minor limit vs 128_000 minor used -> remaining -127_900 (over).
    fireEvent.change(await screen.findByLabelText(DEPOSIT_DAY_LABEL), { target: { value: '1' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))

    expect(await screen.findByText(t('responsible.limit.over'))).toBeInTheDocument()
    const status = await api.responsible.getStatus('CNY')
    expect(status.limits).toContainEqual({ kind: 1, period: 1, value: 100, remaining: -127_900 })
  })

  it('shows remaining session time in minutes for a duration limit', async () => {
    responsibleMock.seedResponsibleSessionSeconds('s1', 120)
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    fireEvent.change(await screen.findByLabelText(t('responsible.limit.kind')), { target: { value: '4' } })
    fireEvent.change(screen.getByLabelText(t('responsible.limit.sessionValue'), { exact: false }), { target: { value: '60' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))

    // 3600s limit - 120s used = 3480s -> 58 minutes remaining.
    expect(await screen.findByText(`58 ${t('responsible.limit.minutes')}`)).toBeInTheDocument()
  })

  it('shows a pending increase and cancels it', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    const input = await screen.findByLabelText(DEPOSIT_DAY_LABEL)
    fireEvent.change(input, { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))
    expect(await screen.findByText(t('responsible.limit.effective'))).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText(DEPOSIT_DAY_LABEL), { target: { value: '2000' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))
    expect(await screen.findByText(t('responsible.limit.pending'), { exact: false })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.cancel') }))
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: t('responsible.limit.cancel') })).not.toBeInTheDocument(),
    )
    expect((await api.responsible.getStatus('CNY')).pending).toEqual([])
  })

  it('starts cooling-off only after confirming the dialog', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    fireEvent.click(await screen.findByRole('button', { name: t('responsible.cooling.24h') }))
    expect(screen.getByRole('dialog', { name: t('responsible.cooling.confirmTitle') })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: t('responsible.cooling.confirm') }))

    expect(await screen.findByText(t('responsible.status.cooling'))).toBeInTheDocument()
  })

  it('requires typing SELF-EXCLUSION before self-exclusion can be confirmed', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    fireEvent.click(await screen.findByRole('button', { name: t('responsible.exclusion.permanent') }))
    const confirm = screen.getByRole('button', { name: t('responsible.exclusion.confirm') })
    expect(confirm).toBeDisabled()

    fireEvent.change(screen.getByLabelText(t('responsible.exclusion.confirmLabel')), {
      target: { value: 'SELF-EXCLUSION' },
    })
    expect(confirm).toBeEnabled()
    fireEvent.click(confirm)

    expect(await screen.findByText(t('responsible.status.selfExcluded'))).toBeInTheDocument()
    expect((await api.responsible.getStatus('CNY')).marketingBlocked).toBe(true)
  })

  it('renders day/week/month statistics in minor units', async () => {
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    expect(await screen.findByText(t('responsible.stats.day'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.stats.week'))).toBeInTheDocument()
    expect(screen.getByText(t('responsible.stats.month'))).toBeInTheDocument()
    expect(screen.getAllByText(formatMoney(128_000, 'CNY')).length).toBeGreaterThan(0)
  })

  it('maps a server RG_RESTRICTION_ACTIVE rejection to neutral error copy', async () => {
    await responsibleMock.startSelfExclusion('permanent')
    renderWithProviders(<ResponsiblePage />, { route: '/responsible' })

    fireEvent.change(await screen.findByLabelText(DEPOSIT_DAY_LABEL), { target: { value: '1000' } })
    fireEvent.click(screen.getByRole('button', { name: t('responsible.limit.save') }))

    expect(await screen.findByText(t('responsible.error.restrictionActive'))).toBeInTheDocument()
  })
})