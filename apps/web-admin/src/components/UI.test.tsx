import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { Notice } from './UI'

afterEach(cleanup)

describe('Notice', () => {
  it('错误通知使用 alert，成功和 informational 通知使用 status', () => {
    const { rerender } = render(<Notice tone="danger">审批失败</Notice>)
    expect(screen.getByRole('alert')).toHaveTextContent('审批失败')

    rerender(<Notice tone="success">审批成功</Notice>)
    expect(screen.getByRole('status')).toHaveTextContent('审批成功')

    rerender(<Notice tone="info">正在查询</Notice>)
    expect(screen.getByRole('status')).toHaveTextContent('正在查询')
  })
})
