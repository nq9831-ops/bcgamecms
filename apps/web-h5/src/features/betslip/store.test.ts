import { renderHook } from '@testing-library/react'
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useBetSlip, useBetSlipTotal, useBetSlipTotalLabel } from './store'

const selection = {
  id: 't-a1:banker',
  market: 'banker' as const,
  odds: '1.95',
  stakeMinor: 10_000,
}

describe('useBetSlip（注单状态）', () => {
  beforeEach(() => {
    useBetSlip.getState().clear()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('为每个选择生成幂等键，更新注额时保留该键', () => {
    useBetSlip.getState().add(selection)
    useBetSlip.getState().add({ ...selection, id: 't-a1:player', market: 'player' })

    const first = useBetSlip.getState().selections
    expect(first[0]?.idempotencyKey).toEqual(expect.any(String))
    expect(first[0]?.idempotencyKey).not.toBe(first[1]?.idempotencyKey)

    useBetSlip.getState().setStake(selection.id, 12_000)
    expect(useBetSlip.getState().selections[0]?.idempotencyKey).toBe(first[0]?.idempotencyKey)

    useBetSlip.getState().remove(selection.id)
    useBetSlip.getState().add(selection)
    expect(useBetSlip.getState().selections[0]?.idempotencyKey).not.toBe(first[0]?.idempotencyKey)
  })

  it('crypto.randomUUID 不可用时仍生成稳定的降级幂等键', () => {
    vi.stubGlobal('crypto', undefined)
    useBetSlip.getState().add(selection)
    const key = useBetSlip.getState().selections[0]?.idempotencyKey
    expect(key).toEqual(expect.any(String))
    expect(key).not.toBe('')

    useBetSlip.getState().setStake(selection.id, 1_000)
    expect(useBetSlip.getState().selections[0]?.idempotencyKey).toBe(key)
  })

  it('add 去重、remove、clear 与合计金额', () => {
    const { result } = renderHook(() => ({
      selections: useBetSlip((state) => state.selections),
      total: useBetSlipTotal(),
      label: useBetSlipTotalLabel(),
    }))

    act(() => {
      useBetSlip.getState().add({ id: 't-a1:banker', market: 'banker', odds: '1.95', stakeMinor: 10_000 })
    })
    act(() => {
      useBetSlip
        .getState()
        .add({ id: 't-a1:tie', market: 'tie', odds: '8.00', stakeMinor: 2_500 })
    })
    expect(result.current.selections).toHaveLength(2)
    expect(result.current.total).toBe(12_500)

    // 同 id 再加一次：覆盖而非追加
    act(() => {
      useBetSlip
        .getState()
        .add({ id: 't-a1:tie', market: 'tie', odds: '8.00', stakeMinor: 5_000 })
    })
    expect(result.current.selections).toHaveLength(2)
    expect(result.current.total).toBe(15_000)

    act(() => {
      useBetSlip.getState().remove('t-a1:banker')
    })
    expect(result.current.selections).toHaveLength(1)
    expect(result.current.label).toBe('¥50.00')

    act(() => {
      useBetSlip.getState().clear()
    })
    expect(result.current.selections).toHaveLength(0)
    expect(result.current.total).toBe(0)
  })
})
