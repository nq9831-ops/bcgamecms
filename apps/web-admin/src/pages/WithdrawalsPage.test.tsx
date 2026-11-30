import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api, setToken } from '../lib/api'
import type { Page, Withdrawal } from '../lib/types'
import { WithdrawalsPage } from './WithdrawalsPage'

function withdrawal(id: string, status: number): Withdrawal {
  return {
    id,
    tenant_id: 't1',
    user_id: 'u1',
    amount_minor: 100,
    fee_minor: 0,
    currency: 'USD',
    status,
    created_at: '2026-11-29T07:00:00Z',
  }
}

function page(items: Withdrawal[]): Page<Withdrawal> {
  return { items, next_cursor: '' }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

afterEach(() => vi.restoreAllMocks())

describe('WithdrawalsPage 队列竞态', () => {
  it('切换队列时取消上一队列的请求', async () => {
    const pending = deferred<Page<Withdrawal>>()
    const signals: AbortSignal[] = []
    vi.spyOn(api, 'withdrawals').mockImplementation((query, signal) => {
      if (signal) signals.push(signal)
      if (query.status === 1) return pending.promise
      return Promise.resolve(page(query.status === 3 ? [withdrawal('W-PAYING', 3)] : []))
    })

    const user = userEvent.setup()
    setToken('test-token')
    render(<WithdrawalsPage />)
    await waitFor(() => expect(api.withdrawals).toHaveBeenCalledTimes(2))
    const previousSignals = [...signals]

    await user.click(screen.getByRole('tab', { name: '打款中' }))
    expect(await screen.findByText('W-PAYING')).toBeInTheDocument()
    expect(previousSignals).toHaveLength(2)
    expect(previousSignals.every((signal) => signal.aborted)).toBe(true)

    await act(async () => pending.resolve(page([withdrawal('W-REVIEW', 1)])))
  })

  it('忽略取消后仍迟到的旧队列响应', async () => {
    const pending = deferred<Page<Withdrawal>>()
    vi.spyOn(api, 'withdrawals').mockImplementation((query) => {
      if (query.status === 1) return pending.promise
      return Promise.resolve(page(query.status === 3 ? [withdrawal('W-PAYING', 3)] : []))
    })

    const user = userEvent.setup()
    setToken('test-token')
    render(<WithdrawalsPage />)
    await waitFor(() => expect(api.withdrawals).toHaveBeenCalledTimes(2))
    await user.click(screen.getByRole('tab', { name: '打款中' }))
    expect(await screen.findByText('W-PAYING')).toBeInTheDocument()

    await act(async () => pending.resolve(page([withdrawal('W-REVIEW', 1)])))
    expect(screen.queryByText('W-REVIEW')).not.toBeInTheDocument()
    expect(screen.getByText('W-PAYING')).toBeInTheDocument()
  })
})
