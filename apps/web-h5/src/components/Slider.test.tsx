import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Slider } from './Slider'

afterEach(cleanup)

describe('Slider', () => {
  it('渲染原生 range，aria-valuetext 使用 formatValue', () => {
    const onChange = vi.fn()
    render(
      <Slider
        min={100}
        max={1000}
        step={100}
        value={300}
        onChange={onChange}
        label="单日限额"
        formatValue={(value) => `¥${value}`}
      />,
    )

    const slider = screen.getByRole('slider', { name: '单日限额' })
    expect(slider).toHaveAttribute('min', '100')
    expect(slider).toHaveAttribute('max', '1000')
    expect(slider).toHaveAttribute('step', '100')
    expect(slider).toHaveAttribute('aria-valuetext', '¥300')
    expect(screen.getByText('¥300')).toBeInTheDocument()

    fireEvent.change(slider, { target: { value: '500' } })
    expect(onChange).toHaveBeenCalledWith(500)
  })
})
