import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ListGroup, ListRow } from './ListGroup'

afterEach(cleanup)

describe('ListGroup / ListRow', () => {
  it('渲染分组标题，有 onClick 的行是真实 button', () => {
    const onClick = vi.fn()
    render(
      <ListGroup header="账户">
        <ListRow title="账户与安全" subtitle="登录、设备管理" value="已开启" chevron onClick={onClick} />
        <ListRow title="语言" value="简体中文" />
      </ListGroup>,
    )

    expect(screen.getByText('账户')).toBeInTheDocument()

    const actionRow = screen.getByRole('button', { name: /账户与安全/ })
    fireEvent.click(actionRow)
    expect(onClick).toHaveBeenCalledTimes(1)

    // 无 onClick 的行不是按钮
    expect(screen.getByText('语言').closest('button')).toBeNull()
    expect(screen.getByText('登录、设备管理')).toBeInTheDocument()
    expect(screen.getByText('已开启')).toBeInTheDocument()
  })
})
