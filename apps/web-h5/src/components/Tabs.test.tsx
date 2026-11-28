import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { Tabs } from './Tabs'

afterEach(cleanup)

const options = [
  { value: 'all', label: '全部' },
  { value: 'open', label: '未结算' },
  { value: 'settled', label: '已结算' },
]

function ControlledTabs({ variant }: { variant?: 'underline' | 'pill' }) {
  const [value, setValue] = useState('all')
  return <Tabs options={options} value={value} onChange={setValue} variant={variant} />
}

describe('Tabs', () => {
  it('渲染 tablist 与 aria-selected，点击切换', () => {
    render(<ControlledTabs />)

    expect(screen.getByRole('tablist')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '全部' })).toHaveAttribute('aria-selected', 'true')

    fireEvent.click(screen.getByRole('tab', { name: '已结算' }))
    expect(screen.getByRole('tab', { name: '已结算' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tab', { name: '全部' })).toHaveAttribute('aria-selected', 'false')
  })

  it('pill 变体同样可用', () => {
    render(<ControlledTabs variant="pill" />)
    const open = screen.getByRole('tab', { name: '未结算' })
    fireEvent.click(open)
    expect(open).toHaveAttribute('aria-selected', 'true')
  })
})
