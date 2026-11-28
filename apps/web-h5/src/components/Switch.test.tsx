import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Switch } from './Switch'

afterEach(cleanup)

function ControlledSwitch() {
  const [checked, setChecked] = useState(false)
  return <Switch checked={checked} onChange={setChecked} label="接收推送" />
}

describe('Switch', () => {
  it('渲染 role=switch，点击切换 aria-checked', () => {
    render(<ControlledSwitch />)
    const toggle = screen.getByRole('switch', { name: '接收推送' })

    expect(toggle).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-checked', 'true')
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-checked', 'false')
  })

  it('禁用时不可交互', () => {
    const onChange = vi.fn()
    render(<Switch checked={false} onChange={onChange} label="接收推送" disabled />)

    const toggle = screen.getByRole('switch', { name: '接收推送' })
    expect(toggle).toBeDisabled()
    expect(toggle).toHaveAttribute('aria-checked', 'false')
  })
})
