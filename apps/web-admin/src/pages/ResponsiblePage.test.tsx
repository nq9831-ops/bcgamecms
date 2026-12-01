import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, api, setToken } from '../lib/api'
import { formatMoney } from '../lib/format'
import type { RgStatus } from '../lib/types'
import { ResponsiblePage } from './ResponsiblePage'

// 与 DiffsPage 等页面测试一致：在本文件内定义 renderPage()，mock 掉 api 层。
function renderPage() {
  setToken('test-token')
  return render(<ResponsiblePage />)
}

function statusFixture(overrides: Partial<RgStatus> = {}): RgStatus {
  return {
    currency: 'CNY',
    restrictions: [],
    limits: [{ kind: 1, period: 1, value: 100000, remaining: 50000 }],
    pending: [],
    usage: { deposits: 50000, wagers: 20000, net_minor: -5000, loss_minor: 5000, session_seconds: 3661, daily_seconds: 7200 },
    reminders: [],
    marketing_blocked: false,
    help: [],
    ...overrides,
  }
}

async function queryUser(user: ReturnType<typeof userEvent.setup>, id = 'u1') {
  await user.type(screen.getByLabelText('用户 ID'), id)
  await user.click(screen.getByRole('button', { name: '查询' }))
}

afterEach(() => vi.restoreAllMocks())

describe('ResponsiblePage', () => {
  it('渲染租户/用户查询栏，未查询时不展示状态区块', () => {
    renderPage()
    expect(screen.getByLabelText('租户 ID')).toHaveValue('t1')
    expect(screen.getByLabelText('用户 ID')).toBeInTheDocument()
    expect(screen.getByLabelText('币种')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '查询' })).toBeInTheDocument()
    expect(screen.getByText('输入用户 ID 查询负责任博彩状态')).toBeInTheDocument()
    expect(screen.queryByText('活跃限制')).not.toBeInTheDocument()
  })

  it('查询加载用户的限制、限额、pending、统计与在线时长', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({
      restrictions: [{ id: 'r1', kind: 1, starts_at: '2026-11-29T06:30:00Z', ends_at: '2026-11-30T06:30:00Z', reason: 'risk' }],
      pending: [{ id: 'chg1', kind: 1, period: 1, value: 200000, effective_at: '2026-12-02T06:30:00Z' }],
    }))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)

    expect(await screen.findByText('活跃限制')).toBeInTheDocument()
    expect(api.rgUser).toHaveBeenCalledWith('u1', 't1', 'CNY')
    expect(screen.getByText('冷静期')).toBeInTheDocument()
    expect(screen.getByText('生效限额')).toBeInTheDocument()
    expect(screen.getAllByText(formatMoney(100000, 'CNY')).length).toBeGreaterThan(0)
    expect(screen.getByText('剩余')).toBeInTheDocument()
    expect(screen.getByText('待生效变更')).toBeInTheDocument()
    expect(screen.getByText(formatMoney(200000, 'CNY'))).toBeInTheDocument()
    expect(screen.getByText('今日统计')).toBeInTheDocument()
    expect(screen.getByText('1 小时 1 分')).toBeInTheDocument()
    expect(screen.getByText('2 小时 0 分')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /解除|移除自我排除/ })).not.toBeInTheDocument()
  })

  it('查询使用所选租户与币种', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({ currency: 'USDT' }))
    const user = userEvent.setup()
    renderPage()
    const tenant = screen.getByLabelText('租户 ID')
    await user.clear(tenant)
    await user.type(tenant, 't2')
    await user.selectOptions(screen.getByLabelText('币种'), 'USDT')
    await queryUser(user)

    await screen.findByText('活跃限制')
    expect(api.rgUser).toHaveBeenCalledWith('u1', 't2', 'USDT')
  })

  // 币种清单必须与玩家端一致（web-h5 的 Currency 联合类型 = CNY | USDT | BTC）：
  // 操作员要能选中 BTC 才能查到玩家的 BTC 限额，而 USD 没有玩家能设置，不应提供。
  it('查询与代设限额的币种下拉都只提供 CNY/USDT/BTC', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockResolvedValue({ status: 'applied' })
    const user = userEvent.setup()
    renderPage()

    const offered = (label: string) =>
      Array.from(screen.getByLabelText(label).querySelectorAll('option')).map((option) => option.getAttribute('value'))

    expect(offered('币种')).toEqual(['CNY', 'USDT', 'BTC'])

    await queryUser(user)
    await screen.findByText('活跃限制')
    expect(offered('限额币种')).toEqual(['CNY', 'USDT', 'BTC'])

    // BTC 限额确实可从后台代设，而不是只出现在下拉里。
    await user.selectOptions(screen.getByLabelText('限额币种'), 'BTC')
    await user.type(screen.getByLabelText('限额值'), '500000')
    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText('已生效')).toBeInTheDocument()
    expect(api.rgSetLimit).toHaveBeenCalledWith('u1', { tenant_id: 't1', currency: 'BTC', kind: 1, period: 1, value: 500000 })
  })

  it('代设限额立即生效并刷新状态', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockResolvedValue({ status: 'applied' })
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    await user.type(screen.getByLabelText('限额值'), '50000')
    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText('已生效')).toBeInTheDocument()
    expect(api.rgSetLimit).toHaveBeenCalledWith('u1', { tenant_id: 't1', currency: 'CNY', kind: 1, period: 1, value: 50000 })
    await waitFor(() => expect(api.rgUser).toHaveBeenCalledTimes(2))
  })

  it('限额值留空时前端拦截，不移除限额也不发送请求', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockResolvedValue({ status: 'applied' })
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText(/不能移除玩家已有限额/)).toBeInTheDocument()
    expect(api.rgSetLimit).not.toHaveBeenCalled()
    expect(screen.queryByText('已生效')).not.toBeInTheDocument()
  })

  it('当前有生效限额时拒绝提交更高的值并提示收紧口径', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockResolvedValue({ status: 'applied' })
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    // 表单以当前生效限额为上限（100000）。
    expect(screen.getByLabelText('限额值')).toHaveAttribute('max', '100000')

    await user.type(screen.getByLabelText('限额值'), '150000')
    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText(/不能调高或移除限额/)).toBeInTheDocument()
    expect(api.rgSetLimit).not.toHaveBeenCalled()
    expect(screen.queryByText('已生效')).not.toBeInTheDocument()
  })

  it('服务端以 409 RG_ADMIN_RELAX_FORBIDDEN 拒绝时提示不能调高或移除', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockRejectedValue(new ApiError('RG_ADMIN_RELAX_FORBIDDEN', 'an operator cannot raise the active limit', 409))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    // 限额币种与查询币种不同，前端拿不到该币种的生效值，交由服务端裁定。
    await user.selectOptions(screen.getByLabelText('限额币种'), 'USDT')
    await user.type(screen.getByLabelText('限额值'), '500000')
    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText(/不能调高或移除已有限额/)).toBeInTheDocument()
    expect(screen.getByText(/RG_ADMIN_RELAX_FORBIDDEN/)).toBeInTheDocument()
    expect(screen.queryByText('已生效')).not.toBeInTheDocument()
  })

  it('强制冷静期必须填写原因，提交后刷新状态', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgForceCooling').mockResolvedValue({ id: 'r2', kind: 1, starts_at: '2026-11-29T06:30:00Z', ends_at: '2026-12-06T06:30:00Z', reason: 'risk' })
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    await user.click(screen.getByRole('button', { name: '强制冷静期' }))
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '确认' }))
    expect(await screen.findByText('请填写原因')).toBeInTheDocument()
    expect(api.rgForceCooling).not.toHaveBeenCalled()

    await user.selectOptions(screen.getByLabelText('时长'), '7d')
    await user.type(screen.getByLabelText('原因'), 'risk')
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await screen.findByText('已提交')).toBeInTheDocument()
    expect(api.rgForceCooling).toHaveBeenCalledWith('u1', { tenant_id: 't1', duration: '7d', reason: 'risk' })
    await waitFor(() => expect(api.rgUser).toHaveBeenCalledTimes(2))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('设置限额遇到 409 RG_RESTRICTION_ACTIVE 时提示不能修改已自我排除用户', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgSetLimit').mockRejectedValue(new ApiError('RG_RESTRICTION_ACTIVE', 'user is self-excluded; limits cannot be changed', 409))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    await user.type(screen.getByLabelText('限额值'), '50000')
    await user.click(screen.getByRole('button', { name: '设置限额' }))

    expect(await screen.findByText(/无法修改已自我排除的用户/)).toBeInTheDocument()
    expect(screen.getByText(/RG_RESTRICTION_ACTIVE/)).toBeInTheDocument()
    expect(screen.queryByText('已生效')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /解除|移除自我排除/ })).not.toBeInTheDocument()
  })

  it('强制冷静期遇到 409 时同样提示且不提供解除按钮', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture())
    vi.spyOn(api, 'rgForceCooling').mockRejectedValue(new ApiError('RG_RESTRICTION_ACTIVE', 'an active restriction cannot be shortened or lifted', 409))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)
    await screen.findByText('活跃限制')

    await user.click(screen.getByRole('button', { name: '强制冷静期' }))
    await user.type(screen.getByLabelText('原因'), 'risk')
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await screen.findByText(/无法修改已自我排除的用户/)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /解除|移除自我排除/ })).not.toBeInTheDocument()
  })

  it('自我排除用户展示永久限制与不可解除提示', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({
      marketing_blocked: true,
      restrictions: [{ id: 'r9', kind: 2, starts_at: '2026-11-01T00:00:00Z', ends_at: null, reason: '' }],
    }))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)

    expect(await screen.findByText('自我排除')).toBeInTheDocument()
    expect(screen.getByText('永久')).toBeInTheDocument()
    expect(screen.getByText(/后台不提供解除操作/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /解除|移除自我排除/ })).not.toBeInTheDocument()
  })

  it('生效限额表展示剩余额度（金额 minor 格式化）', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({
      limits: [{ kind: 1, period: 1, value: 200000, remaining: 150000 }],
    }))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)

    expect(await screen.findByText('剩余')).toBeInTheDocument()
    expect(screen.getByText(formatMoney(150000, 'CNY'))).toBeInTheDocument()
  })

  it('超限限额（remaining 为负）显示已超限', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({
      limits: [{ kind: 1, period: 1, value: 10000, remaining: -5000 }],
    }))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)

    expect(await screen.findByText('已超限')).toBeInTheDocument()
  })

  it('时长限额剩余按秒/分展示，恰好用完显示 0', async () => {
    vi.spyOn(api, 'rgUser').mockResolvedValue(statusFixture({
      limits: [
        { kind: 4, period: 4, value: 7200, remaining: 3600 },
        { kind: 5, period: 1, value: 7200, remaining: 0 },
      ],
    }))
    const user = userEvent.setup()
    renderPage()
    await queryUser(user)

    expect(await screen.findByText('1 小时 0 分')).toBeInTheDocument()
    expect(screen.getByText('0 秒')).toBeInTheDocument()
  })
})