import { act, cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Link, Route, Routes } from 'react-router-dom'
import { AppLayout } from '../../app/layout/AppLayout'
import { api } from '../../lib/api'
import { MOCK_TABLES } from '../../lib/api/mock/game'
import type { PlaceBetInput, TableState } from '../../lib/api/types'
import { syncServerTime } from '../../lib/time/serverTime'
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

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('离开桌台时清空选择，避免其他页面提交旧局注单', async () => {
    const { unmount } = renderTablePage()
    fireEvent.click(await screen.findByRole('button', { name: '庄 1.95' }))
    expect(useBetSlip.getState().selections).toHaveLength(1)

    unmount()
    expect(useBetSlip.getState().selections).toHaveLength(0)
  })

  it('切换到其他桌台时清空选择', async () => {
    renderWithProviders(
      <Routes>
        <Route element={<AppLayout />}>
          <Route
            path="/table/:id"
            element={
              <>
                <Link to="/table/t-baccarat-a1">{t('game.playNow')}</Link>
                <TablePage />
              </>
            }
          />
        </Route>
      </Routes>,
      { route: '/table/baccarat-01' },
    )
    fireEvent.click(await screen.findByRole('button', { name: '庄 1.95' }))
    expect(useBetSlip.getState().selections).toHaveLength(1)

    fireEvent.click(screen.getByRole('link', { name: t('game.playNow') }))
    expect(useBetSlip.getState().selections).toHaveLength(0)
  })

  it('使用服务端封盘时间倒计时，并随刷新的服务端时间重新校准', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(1_000_000)
    const serverTimeMs = 1_700_000_000_000
    let roundId = 'round-1'
    const table: TableState = {
      ...MOCK_TABLES[0]!,
      serverTimeMs,
      closesAtMs: serverTimeMs + 10_000,
      countdownMs: 10_000,
      roundId,
    }
    vi.spyOn(api.game, 'getTable').mockImplementation(async (id) => ({
      ...table,
      id,
    }))

    const { unmount } = renderTablePage('/table/clock-test')
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(screen.getByRole('timer')).toHaveTextContent('00:10')
    fireEvent.click(screen.getByRole('button', { name: '庄 1.95' }))
    expect(useBetSlip.getState().selections).toHaveLength(1)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000)
    })
    expect(screen.getByRole('timer')).toHaveTextContent('00:08')

    // 模拟设备时钟跳变：刷新后的服务端时间与封盘时间必须覆盖设备时钟跳变。
    vi.setSystemTime(2_000_000)
    roundId = 'round-2'
    table.roundId = roundId
    table.serverTimeMs += 30_000
    table.countdownMs = 12_000
    table.closesAtMs = table.serverTimeMs + table.countdownMs
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000)
    })
    expect(api.game.getTable).toHaveBeenCalledTimes(2)
    expect(screen.getByRole('timer')).toHaveTextContent(/^00:1[12]$/)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(useBetSlip.getState().selections).toHaveLength(0)
    unmount()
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

const TABLE_ID = 'baccarat-01'
const VALID_BET: PlaceBetInput = {
  tableId: TABLE_ID,
  roundId: MOCK_TABLES[0]!.roundId,
  market: 'banker',
  stakeMinor: 1_000,
  currency: 'CNY',
  idempotencyKey: 'valid-key',
}

function validBet(overrides: Partial<PlaceBetInput> = {}): PlaceBetInput {
  return { ...VALID_BET, roundId: MOCK_TABLES[0]!.roundId, ...overrides }
}

describe('mock placeBet（服务端校验）', () => {
  const table = MOCK_TABLES[0]!
  const originalClosesAtMs = table.closesAtMs

  beforeEach(() => {
    syncServerTime(Date.now())
    table.closesAtMs = originalClosesAtMs
  })

  afterEach(() => {
    table.closesAtMs = originalClosesAtMs
  })

  it('同键同参重试返回同一注单，同键不同参拒绝', async () => {
    const first = await api.game.placeBet(validBet())
    expect(first).toMatchObject({ ok: true, status: 'pending' })
    expect(first.betId).toEqual(expect.any(String))
    expect(await api.game.placeBet(validBet({ ...VALID_BET }))).toEqual(first)

    expect(await api.game.placeBet(validBet({ stakeMinor: 2_000 }))).toEqual({
      ok: false,
      message: 'bet.error.idempotencyConflict',
    })
  })

  it('拒绝旧局、锁定桌台、超过封盘时间和越界注额', async () => {
    expect(await api.game.placeBet(validBet({ idempotencyKey: 'stale', roundId: 'old-round' }))).toEqual({
      ok: false,
      message: 'game.error.roundClosed',
    })
    table.closesAtMs = Date.now() - 1
    expect(await api.game.placeBet(validBet({ idempotencyKey: 'expired' }))).toEqual({
      ok: false,
      message: 'game.error.tableLocked',
    })
    table.closesAtMs = originalClosesAtMs

    const locked = MOCK_TABLES.find((item) => item.id === 't-baccarat-b2')!
    expect(
      await api.game.placeBet(validBet({
        idempotencyKey: 'locked',
        tableId: locked.id,
        roundId: locked.roundId,
      })),
    ).toEqual({ ok: false, message: 'game.error.tableLocked' })
    expect(await api.game.placeBet(validBet({ idempotencyKey: 'below', stakeMinor: 999 }))).toEqual({
      ok: false,
      message: 'game.error.stakeOutOfRange',
    })
    expect(await api.game.placeBet(validBet({ idempotencyKey: 'above', stakeMinor: 5_000_001 }))).toEqual({
      ok: false,
      message: 'bet.error.limit',
    })
  })

  it('getTable 返回与服务端时钟一致的封盘时间和倒计时', async () => {
    const result = await api.game.getTable(TABLE_ID)
    expect(result).not.toBeNull()
    expect(result?.closesAtMs).toEqual(expect.any(Number))
    expect(result?.serverTimeMs).toEqual(expect.any(Number))
    expect(Math.abs((result?.countdownMs ?? 0) - ((result?.closesAtMs ?? 0) - (result?.serverTimeMs ?? 0)))).toBeLessThanOrEqual(1)
    expect(result?.closesAtMs).toBeGreaterThan(Date.now())
  })
})
