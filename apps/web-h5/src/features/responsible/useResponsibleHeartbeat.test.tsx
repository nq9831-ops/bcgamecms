import { act, cleanup, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import type { ResponsibleReminder } from '../../lib/api'
import { setAccessToken } from '../../lib/api/http/token'
import { renderWithProviders } from '../../test/render'
import { useResponsibleHeartbeat } from './useResponsibleHeartbeat'

function Probe({ intervalMs }: { intervalMs?: number }) {
  const reminders = useResponsibleHeartbeat(intervalMs)
  return <output data-testid="count">{reminders.length}</output>
}

beforeEach(() => {
  setAccessToken('token-heartbeat')
  window.sessionStorage.clear()
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  setAccessToken(null)
  window.sessionStorage.clear()
})

describe('useResponsibleHeartbeat', () => {
  it('beats immediately and every 60s while visible and logged in', async () => {
    vi.useFakeTimers()
    const activity = vi.spyOn(api.responsible, 'activity').mockResolvedValue([])
    renderWithProviders(<Probe />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
    expect(activity).toHaveBeenCalledTimes(1)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000)
    })
    expect(activity).toHaveBeenCalledTimes(2)
  })

  it('does not beat while the document is hidden', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const activity = vi.spyOn(api.responsible, 'activity').mockResolvedValue([])
    renderWithProviders(<Probe />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000)
    })
    expect(activity).not.toHaveBeenCalled()
  })

  it('does not beat when logged out', async () => {
    vi.useFakeTimers()
    setAccessToken(null)
    const activity = vi.spyOn(api.responsible, 'activity').mockResolvedValue([])
    renderWithProviders(<Probe />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000)
    })
    expect(activity).not.toHaveBeenCalled()
  })

  it('reuses a session_id stored in sessionStorage', async () => {
    vi.useFakeTimers()
    const activity = vi.spyOn(api.responsible, 'activity').mockResolvedValue([])
    renderWithProviders(<Probe />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
    const first = window.sessionStorage.getItem('bcgame.rg.session_id')
    expect(first).toBeTruthy()
    expect(activity).toHaveBeenLastCalledWith(first)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000)
    })
    expect(window.sessionStorage.getItem('bcgame.rg.session_id')).toBe(first)
    expect(activity).toHaveBeenLastCalledWith(first)
  })

  it('exposes reminders returned by activity', async () => {
    vi.useFakeTimers()
    const reminder: ResponsibleReminder = { id: 'rem-1', kind: 'online_time', createdAtMs: 1 }
    vi.spyOn(api.responsible, 'activity').mockResolvedValue([reminder])
    renderWithProviders(<Probe />)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
    })
    expect(screen.getByTestId('count')).toHaveTextContent('1')
  })
})