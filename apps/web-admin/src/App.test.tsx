import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { server } from './mocks/server'
import { formatMoney } from './lib/format'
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

  it('filters the dashboard by the selected tenant and remembers it', async () => {
    const user = await login()
    const tenants: string[] = []
    server.use(http.get('http://127.0.0.1:8085/v1/admin/reports/daily', ({ request }) => {
      tenants.push(new URL(request.url).searchParams.get('tenant_id') ?? '')
      return HttpResponse.json({
        tenant_id: 't2', date: '2026-11-30', currency: 'USD',
        deposit_amount_minor: 0, deposit_count: 0, withdrawal_amount_minor: 0, withdrawal_count: 0,
        stake_amount_minor: 0, settled_stake_amount_minor: 0, payout_amount_minor: 0,
        bet_count: 0, settled_bet_count: 0, ggr_minor: 0, net_deposit_minor: 0,
        generated_at: '2026-11-30T00:00:00Z',
      })
    }))
    const input = screen.getByLabelText('租户 ID')
    await user.clear(input)
    await user.type(input, 't2')
    await waitFor(() => expect(tenants).toContain('t2'))
    expect(sessionStorage.getItem('admin-tenant')).toBe('t2')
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

  it('requires confirmation before rejecting a withdrawal', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '提现' }))
    await user.click(await screen.findByRole('button', { name: '拒绝' }))
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByText('W-001')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '拒绝' }))
    await user.click(screen.getByRole('button', { name: '确认拒绝' }))
    await waitFor(() => expect(screen.queryByText('W-001')).not.toBeInTheDocument())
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
    const input = await screen.findByLabelText('CSV 文件') as HTMLInputElement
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

  it('requires confirmation before closing a ticket', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '工单' }))
    await user.click(await screen.findByRole('button', { name: '标记已解决' }))
    await user.click(await screen.findByRole('button', { name: '关闭工单' }))
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '关闭工单' }))
    await user.click(screen.getByRole('button', { name: '确认关闭' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(await screen.findAllByText('已关闭')).toHaveLength(2)
  })

  it('shows the daily report and metric dictionary', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '报表' }))
    expect(await screen.findByText('US$1,000.00')).toBeInTheDocument()
    expect((await screen.findAllByText('GGR')).length).toBeGreaterThan(0)
  })

  it('keeps an independent withdrawal cursor for each pending status', async () => {
    const requests: URL[] = []
    server.use(http.get('http://127.0.0.1:8085/v1/admin/withdrawals', ({ request }) => {
      const url = new URL(request.url)
      requests.push(url)
      const status = url.searchParams.get('status')
      const cursor = url.searchParams.get('cursor')
      if (status === '1') {
        return HttpResponse.json(cursor === 'review-next'
          ? { items: [{ id: 'W-REVIEW-2', tenant_id: 't1', user_id: 'u2', amount_minor: 200, fee_minor: 0, currency: 'USD', status: 1, created_at: '2026-11-29T06:00:00Z' }], next_cursor: '' }
          : { items: [{ id: 'W-REVIEW-1', tenant_id: 't1', user_id: 'u1', amount_minor: 100, fee_minor: 0, currency: 'USD', status: 1, created_at: '2026-11-29T07:00:00Z' }], next_cursor: 'review-next' })
      }
      return HttpResponse.json(cursor === 'risk-next'
        ? { items: [{ id: 'W-RISK-2', tenant_id: 't1', user_id: 'u3', amount_minor: 300, fee_minor: 0, currency: 'USD', status: 2, created_at: '2026-11-29T05:00:00Z' }], next_cursor: '' }
        : { items: [{ id: 'W-RISK-1', tenant_id: 't1', user_id: 'u4', amount_minor: 400, fee_minor: 0, currency: 'USD', status: 2, created_at: '2026-11-29T08:00:00Z' }], next_cursor: 'risk-next' })
    }))
    const user = await login()
    await user.click(screen.getByRole('link', { name: '提现' }))
    expect(await screen.findByText('W-REVIEW-1')).toBeInTheDocument()
    expect(screen.getByText('W-RISK-1')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '加载更多' }))
    expect(await screen.findByText('W-REVIEW-2')).toBeInTheDocument()
    expect(screen.getByText('W-RISK-2')).toBeInTheDocument()
    expect(requests.some((url) => url.searchParams.get('status') === '1' && url.searchParams.get('cursor') === 'review-next')).toBe(true)
    expect(requests.some((url) => url.searchParams.get('status') === '2' && url.searchParams.get('cursor') === 'risk-next')).toBe(true)
    await waitFor(() => expect(screen.queryByRole('button', { name: '加载更多' })).not.toBeInTheDocument())
  })

  it('scopes KYC review requests to the selected tenant', async () => {
    const requests: URL[] = []
    server.use(http.get('http://127.0.0.1:8085/v1/admin/kyc', ({ request }) => {
      const url = new URL(request.url)
      requests.push(url)
      return HttpResponse.json({ items: [{ id: 'K-T2', tenant_id: 't2', user_id: 'u9', doc_type: 'ID_CARD', level: 1, status: 1, cross_tenant_hit: false, created_at: '2026-11-29T06:30:00Z' }], next_cursor: '' })
    }))
    const user = await login()
    await user.click(screen.getByRole('link', { name: 'KYC' }))
    const tenant = await screen.findByLabelText('租户 ID')
    await user.clear(tenant)
    await user.type(tenant, 't2')
    await user.click(screen.getByRole('button', { name: '查询' }))
    expect(await screen.findByText('K-T2')).toBeInTheDocument()
    expect(requests.at(-1)?.searchParams.get('tenant_id')).toBe('t2')
    expect(requests.at(-1)?.searchParams.get('status')).toBe('1')
  })

  it('uses the backend review status label for unresolved differences', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '差异池' }))
    expect(await screen.findByRole('option', { name: '待复核' })).toHaveValue('2')
  })

  it('does not offer close for an already matched reconciliation entry', async () => {
    server.use(http.get('http://127.0.0.1:8085/v1/admin/recon/entries', () => HttpResponse.json([
      { id: 1, tenant_id: 't1', batch_id: 'B-1', platform_order_id: 'DEP-1', channel_order_id: 'CH-1', platform_amount_minor: 100, channel_amount_minor: 100, currency: 'USD', direction: 'credit', match_result: 'matched', created_at: '2026-11-29T06:30:00Z', closed_at: null },
      { id: 2, tenant_id: 't1', batch_id: 'B-1', platform_order_id: null, channel_order_id: 'CH-2', platform_amount_minor: null, channel_amount_minor: 200, currency: 'USD', direction: 'credit', match_result: 'channel_only', created_at: '2026-11-29T06:30:00Z', closed_at: null },
    ])))
    const user = await login()
    await user.click(screen.getByRole('link', { name: '对账' }))
    await screen.findByText('#1')
    const matchedRow = screen.getByText('#1').closest('tr')
    const unmatchedRow = screen.getByText('#2').closest('tr')
    expect(matchedRow).not.toBeNull()
    expect(unmatchedRow).not.toBeNull()
    expect(matchedRow).not.toHaveTextContent('关闭条目')
    expect(unmatchedRow).toHaveTextContent('关闭条目')
  })

  it('opens risk rule management from the navigation', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '风控' }))
    expect(await screen.findByRole('heading', { name: '风控规则' })).toBeInTheDocument()
    expect(await screen.findByText('amount')).toBeInTheDocument()
  })

  it('opens RBAC management and renders the permission dictionary', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '权限' }))
    expect(await screen.findByRole('heading', { name: '权限管理' })).toBeInTheDocument()
    expect(await screen.findByText('diffs.view')).toBeInTheDocument()
  })

  it('manages game display and betting switches', async () => {
    const patches: unknown[] = []
    server.use(
      http.get('http://127.0.0.1:8085/v1/admin/games', () => HttpResponse.json({ items: [{
        game_id: 'speed-baccarat', name: '极速百家乐', category: 'baccarat', status: 'ACTIVE',
        display_enabled: true, accepting_bets: true, rule_version: '1.0.0', asset_key: 'speed-baccarat', sort_order: 10,
      }], next_cursor: '' })),
      http.patch('http://127.0.0.1:8085/v1/admin/games/speed-baccarat/display', async ({ request }) => {
        patches.push(await request.json())
        return HttpResponse.json({ game_id: 'speed-baccarat', name: '极速百家乐', display_enabled: false, accepting_bets: false })
      }),
    )
    const user = await login()
    await user.click(screen.getByRole('link', { name: '游戏开关' }))
    expect(await screen.findByRole('heading', { name: '游戏开关' })).toBeInTheDocument()
    expect(await screen.findByText('极速百家乐')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '隐藏极速百家乐' }))
    expect(await screen.findByRole('button', { name: '显示极速百家乐' })).toBeInTheDocument()
    expect(patches).toEqual([{ tenant_id: 't1', enabled: false }])
  })

  it('approves a payee verification from the admin queue', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '收款验证' }))
    expect(await screen.findByText('PAYEE-1')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '通过' }))
    expect(await screen.findByText(/已审核/)).toBeInTheDocument()
  })

  it('opens responsible gambling operations from the navigation', async () => {
    const user = await login()
    await user.click(screen.getByRole('link', { name: '负责任博彩' }))
    expect(await screen.findByRole('heading', { name: '负责任博彩' })).toBeInTheDocument()
    await user.type(screen.getByLabelText('用户 ID'), 'u1')
    await user.click(screen.getByRole('button', { name: '查询' }))
    expect(await screen.findByText('活跃限制')).toBeInTheDocument()
    expect(screen.getByText(formatMoney(100000, 'CNY'))).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /解除|移除自我排除/ })).not.toBeInTheDocument()
  })
})
