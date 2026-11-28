import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import App from './App'

describe('App 冒烟首页', () => {
  it('渲染余额、主按钮、庄闲和投注项与明暗切换按钮', () => {
    render(<App />)

    // 余额（BalancePill）
    expect(screen.getByText(/¥1,234\.56/)).toBeInTheDocument()

    // 主按钮
    expect(
      screen.getByRole('button', { name: '确认投注 ¥200' }),
    ).toBeInTheDocument()

    // 庄/闲/和三个投注项（OddsButton）
    expect(screen.getByRole('button', { name: /庄\s*1\.95/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /闲\s*2\.05/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /和\s*8\.00/ })).toBeInTheDocument()

    // 明暗切换按钮
    expect(screen.getByRole('button', { name: '切换明暗主题' })).toBeInTheDocument()
  })
})
