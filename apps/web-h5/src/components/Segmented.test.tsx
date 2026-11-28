import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { Segmented } from './Segmented'

afterEach(cleanup)

const options = [
  { value: 'all', label: '全部' },
  { value: 'win', label: '赢' },
  { value: 'lose', label: '输' },
]

function ControlledSegmented() {
  const [value, setValue] = useState('all')
  return <Segmented ariaLabel="筛选" options={options} value={value} onChange={setValue} />
}

describe('Segmented', () => {
  it('渲染 radiogroup 与选中项，点击切换选中', () => {
    render(<ControlledSegmented />)

    expect(screen.getByRole('radiogroup', { name: '筛选' })).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: '全部' })).toHaveAttribute('aria-checked', 'true')

    const win = screen.getByRole('radio', { name: '赢' })
    fireEvent.click(win)
    expect(win).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('radio', { name: '全部' })).toHaveAttribute('aria-checked', 'false')
  })

  it('左右方向键循环切换并移动焦点', () => {
    render(<ControlledSegmented />)
    const group = screen.getByRole('radiogroup', { name: '筛选' })

    fireEvent.keyDown(group, { key: 'ArrowRight' })
    expect(screen.getByRole('radio', { name: '赢' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('radio', { name: '赢' })).toHaveFocus()

    fireEvent.keyDown(group, { key: 'ArrowLeft' })
    expect(screen.getByRole('radio', { name: '全部' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('radio', { name: '全部' })).toHaveFocus()
  })
})
