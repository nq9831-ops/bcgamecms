import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { server } from './mocks/server'
import App from './App'

function renderApp(path = '/') {
  window.history.pushState({}, '', path)
  return render(<App />)
}

async function login() {
  const user = userEvent.setup()
  renderApp('/login')
  await user.type(screen.getByLabelText('Admin Token'), 'test-token')
  await user.click(screen.getByRole('button', { name: '登录后台' }))
  await screen.findByRole('heading', { name: '运营总览' })
  return user
}

describe('web-admin', () => {
  it('stores a token after login and opens dashboard', async () => {
    await login()
    expect(sessionStorage.getItem('admin-token')).toBe('test-token')
    expect(window.location.pathname).toBe('/')
  })

  it('can login from a directly opened protected route', async () => {
    const user = userEvent.setup()
    renderApp('/orders')
    await user.type(await screen.findByLabelText('Admin Token'), 'test-token')
    await user.click(screen.getByRole('button', { name: '登录后台' }))
    expect(await screen.findByRole('heading', { name: '订单查询' })).toBeInTheDocument()
  })

  it('returns to login when the token is expired', async () => {
    sessionStorage.setItem('admin-token', 'expired')
    server.use(http.get('http://127.0.0.1:8085/v1/admin/metrics', ({ request }) =>
      request.headers.get('authorization') === 'Bearer expired'
        ? HttpResponse.json({ error: { code: 'UNAUTHORIZED', message: 'expired' } }, { status: 401 })
        : HttpResponse.json([])))
    renderApp('/')
    await screen.findByRole('heading', { name: '运营后台' })
    expect(sessionStorage.getItem('admin-token')).toBeNull()
    expect(window.location.pathname).toBe('/login')
  })

  it('loads the next cursor of orders', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '订单' }))
    expect(await screen.findByText('DEP-001')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '加载更多' }))
    expect(await screen.findByText('DEP-002')).toBeInTheDocument()
  })

  it('requires confirmation before approving and paying a withdrawal', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '提现' }))
    await user.click(await screen.findByRole('button', { name: '审批通过' }))
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '确认审批通过' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await user.click(screen.getByRole('tab', { name: '打款中' }))
    await user.click(await screen.findByRole('button', { name: '发起打款' }))
    await user.click(screen.getByRole('button', { name: '确认发起打款' }))
    expect(await screen.findByText(/打款已受理/)).toBeInTheDocument()
  })

  it('loads the next cursor of KYC reviews', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: 'KYC' }))
    expect(await screen.findByText('K-001')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '加载更多' }))
    expect(await screen.findByText('K-002')).toBeInTheDocument()
  })

  it('approves and rejects KYC with confirmation', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: 'KYC' }))
    await user.click(await screen.findByRole('button', { name: '通过 K-001' }))
    await user.click(screen.getByRole('button', { name: '确认通过' }))
    await user.click(await screen.findByRole('button', { name: '拒绝 K-002' }))
    await user.type(screen.getByLabelText('拒绝码'), 'DOC_MISMATCH')
    await user.click(screen.getByRole('button', { name: '确认拒绝' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('imports reconciliation CSV and closes an entry', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '对账' }))
    const input = screen.getByLabelText('CSV 文件') as HTMLInputElement
    await user.upload(input, new window.File(['id,amount\nr1,100'], 'batch.csv', { type: 'text/csv' }))
    expect(input.files?.[0].name).toBe('batch.csv')
    await user.click(screen.getByRole('button', { name: '导入批次' }))
    expect(await screen.findByText(/导入成功/)).toBeInTheDocument()
    await user.click((await screen.findAllByRole('button', { name: '关闭条目' }))[0])
    await user.click(screen.getByRole('button', { name: '确认关闭' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('patches ticket status and sends a message', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '工单' }))
    await user.click(await screen.findByRole('button', { name: '标记已解决' }))
    await user.type(await screen.findByLabelText('回复内容'), '已为您处理')
    await user.click(screen.getByRole('button', { name: '发送消息' }))
    expect(await screen.findByText('已为您处理')).toBeInTheDocument()
  })

  it('shows the daily report and metric dictionary', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '报表' }))
    expect(await screen.findByText('US$1,000.00')).toBeInTheDocument()
    expect((await screen.findAllByText('GGR')).length).toBeGreaterThan(0)
  })
})
