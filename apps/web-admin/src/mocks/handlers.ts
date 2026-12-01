import { http, HttpResponse } from 'msw'
import type { ReconEntry, RiskRule } from '../lib/types'

export const base = 'http://127.0.0.1:8085'
const now = '2026-11-29T06:30:00Z'
const initialWithdrawals = [
  { id: 'W-001', tenant_id: 't1', user_id: 'u1', amount_minor: 25000, fee_minor: 100, currency: 'USD', status: 1, created_at: now },
]
const initialKycs = [
  { id: 'K-001', tenant_id: 't1', user_id: 'u1', doc_type: 'ID_CARD', level: 1, status: 1, cross_tenant_hit: true, created_at: now },
  { id: 'K-002', tenant_id: 't1', user_id: 'u2', doc_type: 'PASSPORT', level: 2, status: 1, cross_tenant_hit: false, created_at: now },
]
const initialEntries = [{ id: 1, tenant_id: 't1', batch_id: 'B-001', platform_order_id: null, channel_order_id: 'bank-ref-1', platform_amount_minor: null, channel_amount_minor: 10000, currency: 'USD', direction: 'credit', match_result: 'channel_only', deposit_diff_id: 1, created_at: now, closed_at: null, closed_by: null, resolution: null }]
const initialTicket = { id: 'T-001', ticket_no: 'TK001', tenant_id: 't1', user_id: 'u1', type: 'payment', status: 1, priority: 2, subject: '充值未到账', description: '请核查', resolved_at: null, closed_at: null, created_at: now, updated_at: now, messages: [] as Array<{ id: number; body: string; sender_type: number; created_at: string }> }
const metrics = { ggr: { code: 'ggr', name: 'GGR', category: 'finance', definition: 'settled stake minus payout', formula: 'stake-payout', source_tables: ['bets'], owner: 'finance', version: 1, status: 1 } }
const daily = { tenant_id: 't1', date: '2026-11-29', currency: 'USD', deposit_amount_minor: 100000, deposit_count: 8, withdrawal_amount_minor: 50000, withdrawal_count: 3, stake_amount_minor: 200000, settled_stake_amount_minor: 180000, payout_amount_minor: 150000, bet_count: 20, settled_bet_count: 18, ggr_minor: 30000, net_deposit_minor: 50000, generated_at: now }
const deposits = [
  { id: 'DEP-001', tenant_id: 't1', user_id: 'u1', amount_minor: 10000, credited_minor: 10000, currency: 'USD', status: 4, created_at: now },
  { id: 'DEP-002', tenant_id: 't1', user_id: 'u2', amount_minor: 20000, credited_minor: 20000, currency: 'USD', status: 4, created_at: now },
]
const bets = [{ id: 'BET-001', tenant_id: 't1', user_id: 'u1', game_id: 'dice', total_stake_minor: 1000, total_payout_minor: 0, currency: 'USD', status: 4, placed_at: now }]
const diffs = [{ id: 1, tenant_id: 't1', order_id: 'DEP-001', user_id: 'u1', type: 1, status: 1, diff_minor: 100, currency: 'USD', created_at: now }]
let riskRules: RiskRule[] = [{ id: 1, tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', subject_type: 'user', threshold_minor: 100000, threshold_count: null, window_seconds: null, match_value: null, action: 2, score: 20, enabled: true }]
const adminUsers = [{ id: 1, username: 'ops', status: 1, roles: [{ id: 1, tenant_id: 't1', code: 'superadmin', name: '超级管理员' }] }]
const roles = [{ id: 1, tenant_id: 't1', code: 'superadmin', name: '超级管理员' }]
const permissions = [{ code: 'diffs.view' }, { code: 'risk.rules.manage' }, { code: 'rbac.manage' }, { code: 'payees.review' }]
let payeeVerifications = [{ id: 'PV-1', tenant_id: 't1', payee_id: 'PAYEE-1', user_id: 'u1', status: 1, submitted_at: now, reviewed_at: null, reviewer_id: null, reject_code: null }]
const initialRgLimits = [{ kind: 1, period: 1, value: 100000 }]
let rgLimits = structuredClone(initialRgLimits)
let rgRestrictions: Array<{ id: string; kind: number; starts_at: string; ends_at: string | null; reason: string }> = []
const rgUsage = { deposits: 50000, wagers: 20000, net_minor: -5000, loss_minor: 5000, session_seconds: 3600, daily_seconds: 7200 }
// 剩余额度演示值（value - used）：金额类按今日用量（mock 仅建模当日窗口），
// 时长类按会话/当日秒数；超限保留负值，不钳制。真实后台按各周期口径计算。
function rgLimitRemaining(kind: number, value: number): number {
  if (kind === 4) return value - rgUsage.session_seconds
  if (kind === 5) return value - rgUsage.daily_seconds
  const used = kind === 1 ? rgUsage.deposits : kind === 3 ? rgUsage.wagers : rgUsage.loss_minor
  return value - used
}

let withdrawals = structuredClone(initialWithdrawals)
let kycs = structuredClone(initialKycs)
let entries: ReconEntry[] = structuredClone(initialEntries)
let ticket = structuredClone(initialTicket)

export function resetMockState() {
  withdrawals = structuredClone(initialWithdrawals)
  kycs = structuredClone(initialKycs)
  entries = structuredClone(initialEntries)
  ticket = structuredClone(initialTicket)
  riskRules = [{ id: 1, tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', subject_type: 'user', threshold_minor: 100000, threshold_count: null, window_seconds: null, match_value: null, action: 2, score: 20, enabled: true }]
  payeeVerifications = [{ id: 'PV-1', tenant_id: 't1', payee_id: 'PAYEE-1', user_id: 'u1', status: 1, submitted_at: now, reviewed_at: null, reviewer_id: null, reject_code: null }]
  rgLimits = structuredClone(initialRgLimits)
  rgRestrictions = []
}

export const handlers = [
  http.get(`${base}/v1/admin/metrics`, () => HttpResponse.json(metrics)),
  http.get(`${base}/v1/admin/reports/daily`, () => HttpResponse.json(daily)),
  http.get(`${base}/v1/admin/deposits`, ({ request }) => {
    const cursor = new URL(request.url).searchParams.get('cursor')
    return HttpResponse.json(cursor ? { items: deposits.slice(1), next_cursor: '' } : { items: deposits.slice(0, 1), next_cursor: 'next-deposit' })
  }),
  http.get(`${base}/v1/admin/bets`, () => HttpResponse.json({ items: bets, next_cursor: '' })),
  http.get(`${base}/v1/admin/diffs`, () => HttpResponse.json({ items: diffs, next_cursor: '' })),
  http.post(`${base}/v1/admin/diffs/:id/request-credit`, () => HttpResponse.json({ status: 'requested' })),
  http.post(`${base}/v1/admin/diffs/:id/approve-credit`, () => HttpResponse.json({ status: 'approved' })),
  http.post(`${base}/v1/admin/diffs/:id/reject`, () => HttpResponse.json({ status: 'rejected' })),
  http.post(`${base}/v1/admin/diffs/:id/close`, () => HttpResponse.json({ status: 'closed' })),
  http.get(`${base}/v1/admin/users`, () => HttpResponse.json({ items: [], next_cursor: '' })),
  http.get(`${base}/v1/admin/withdrawals`, ({ request }) => {
    const status = new URL(request.url).searchParams.get('status')
    const items = withdrawals.filter((item) => !status || String(item.status) === status)
    return HttpResponse.json({ items, next_cursor: '' })
  }),
  http.post(`${base}/v1/admin/withdrawals/:id/approve`, async ({ params, request }) => {
    const body = await request.json() as { tenant_id?: string; operator_id?: string }
    if (!body.tenant_id || !body.operator_id) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'tenant_id and operator_id are required' } }, { status: 400 })
    withdrawals = withdrawals.map((item) => item.id === params.id ? { ...item, status: 3 } : item)
    return HttpResponse.json({ status: 'approved' })
  }),
  http.post(`${base}/v1/admin/withdrawals/:id/reject`, async ({ params, request }) => {
    const body = await request.json() as { tenant_id?: string; reject_code?: string; reject_note?: string }
    if (!body.tenant_id || !body.reject_code) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'reject fields are required' } }, { status: 400 })
    withdrawals = withdrawals.map((item) => item.id === params.id ? { ...item, status: 8 } : item)
    return HttpResponse.json({ status: 'rejected' })
  }),
  http.post(`${base}/v1/admin/withdrawals/:id/payout`, async ({ params, request }) => {
    const body = await request.json() as { tenant_id?: string; channel?: string; operator_id?: string }
    if (!body.tenant_id || !body.channel || !body.operator_id) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'payout scope is required' } }, { status: 400 })
    withdrawals = withdrawals.map((item) => item.id === params.id ? { ...item, status: 4 } : item)
    return HttpResponse.json({ id: 1, withdrawal_id: params.id, channel: body.channel, attempt_no: 1, status: 1, reference: '', error_code: '', created_at: now, updated_at: now })
  }),
  http.get(`${base}/v1/admin/withdrawals/:id/payout`, ({ params, request }) => {
    const query = new URL(request.url).searchParams
    if (!query.get('tenant_id') || !query.get('channel') || !query.get('operator_id')) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'payout scope is required' } }, { status: 400 })
    return HttpResponse.json({ id: 1, withdrawal_id: params.id, channel: query.get('channel'), attempt_no: 1, status: 1, reference: '', error_code: '', created_at: now, updated_at: now })
  }),
  http.get(`${base}/v1/admin/kyc`, ({ request }) => {
    const status = new URL(request.url).searchParams.get('status')
    const cursor = new URL(request.url).searchParams.get('cursor')
    const filtered = kycs.filter((item) => !status || String(item.status) === status)
    return HttpResponse.json(cursor ? { items: filtered.slice(1), next_cursor: '' } : { items: filtered.slice(0, 1), next_cursor: filtered.length > 1 ? 'next-kyc' : '' })
  }),
  http.post(`${base}/v1/admin/kyc/:id/approve`, ({ params }) => {
    kycs = kycs.filter((item) => item.id !== params.id)
    return HttpResponse.json({ id: params.id, status: 2, cross_tenant_hit: false })
  }),
  http.post(`${base}/v1/admin/kyc/:id/reject`, ({ params }) => {
    kycs = kycs.filter((item) => item.id !== params.id)
    return HttpResponse.json({ id: params.id, status: 3, cross_tenant_hit: false })
  }),
  http.get(`${base}/v1/admin/kyc/:id/files/:kind`, () => new HttpResponse(new Uint8Array([137, 80, 78, 71]), { headers: { 'Content-Type': 'image/png' } })),
  http.get(`${base}/v1/admin/recon/entries`, () => HttpResponse.json(entries)),
  http.post(`${base}/v1/admin/recon/batches/import`, () => {
    entries = [...entries, { id: 2, tenant_id: 't1', batch_id: 'B-002', platform_order_id: null, channel_order_id: 'bank-ref-2', platform_amount_minor: null, channel_amount_minor: 20000, currency: 'USD', direction: 'credit', match_result: 'channel_only', deposit_diff_id: 2, created_at: now, closed_at: null, closed_by: null, resolution: null }]
    return HttpResponse.json({ batch_id: 'B-002' }, { status: 201 })
  }),
  http.post(`${base}/v1/admin/recon/entries/:id/close`, async ({ params, request }) => {
    const body = await request.json() as { tenant_id?: string; operator_id?: string; resolution?: string }
    if (!body.tenant_id || !body.operator_id || !body.resolution) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'close scope is required' } }, { status: 400 })
    entries = entries.map((item) => item.id === Number(params.id) ? { ...item, closed_at: now, resolution: body.resolution } : item)
    return HttpResponse.json({ status: 'closed' })
  }),
  http.get(`${base}/v1/admin/risk/rules`, () => HttpResponse.json(riskRules)),
  http.post(`${base}/v1/admin/risk/rules`, async ({ request }) => {
    const body = await request.json() as Partial<RiskRule>
    const rule: RiskRule = { id: Date.now(), tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', subject_type: 'user', threshold_minor: null, threshold_count: null, window_seconds: null, match_value: null, action: 2, score: 20, enabled: true, ...body }
    riskRules = [...riskRules, rule]
    return HttpResponse.json(rule, { status: 201 })
  }),
  http.patch(`${base}/v1/admin/risk/rules/:id`, async ({ params, request }) => {
    const body = await request.json() as Record<string, unknown>
    riskRules = riskRules.map((rule) => rule.id === Number(params.id) ? { ...rule, ...body } : rule)
    return HttpResponse.json(riskRules.find((rule) => rule.id === Number(params.id)))
  }),
  http.delete(`${base}/v1/admin/risk/rules/:id`, ({ params }) => {
    riskRules = riskRules.filter((rule) => rule.id !== Number(params.id))
    return HttpResponse.json({ deleted: true })
  }),
  http.get(`${base}/v1/admin/rbac/users`, () => HttpResponse.json({ items: adminUsers, next_cursor: '' })),
  http.get(`${base}/v1/admin/rbac/roles`, () => HttpResponse.json({ items: roles, next_cursor: '' })),
  http.get(`${base}/v1/admin/rbac/permissions`, () => HttpResponse.json({ items: permissions, next_cursor: '' })),
  http.post(`${base}/v1/admin/rbac/users/:id/roles`, () => HttpResponse.json({ bound: true })),
  http.delete(`${base}/v1/admin/rbac/users/:id/roles/:roleId`, () => new HttpResponse(null, { status: 204 })),
  http.get(`${base}/v1/admin/payees/verifications`, () => HttpResponse.json({ items: payeeVerifications })),
  http.post(`${base}/v1/admin/payees/:id/review`, async ({ params, request }) => {
    const body = await request.json() as { approve?: boolean }
    payeeVerifications = payeeVerifications.map((item) => item.payee_id === params.id ? { ...item, status: body.approve ? 2 : 3 } : item)
    return HttpResponse.json({ status: 'reviewed' })
  }),
  http.get(`${base}/v1/admin/tickets`, () => HttpResponse.json({ items: [ticket], next_cursor: '' })),
  http.get(`${base}/v1/admin/tickets/:id`, () => HttpResponse.json(ticket)),
  http.patch(`${base}/v1/admin/tickets/:id`, async ({ request }) => {
    const body = await request.json() as { status?: number }
    ticket = { ...ticket, ...body, updated_at: now }
    return HttpResponse.json(ticket)
  }),
  http.post(`${base}/v1/admin/tickets/:id/messages`, async ({ request }) => {
    const body = await request.json() as { body: string; sender_type?: number }
    const message = { id: ticket.messages.length + 1, body: body.body, sender_type: body.sender_type ?? 2, created_at: now }
    ticket = { ...ticket, messages: [...ticket.messages, message] }
    return HttpResponse.json(message)
  }),
  http.get(`${base}/v1/admin/rg/users/:id`, ({ request }) => {
    const query = new URL(request.url).searchParams
    if (!query.get('tenant_id')) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'tenant_id is required' } }, { status: 400 })
    return HttpResponse.json({
      currency: query.get('currency') || 'CNY',
      restrictions: rgRestrictions,
      limits: rgLimits.map((item) => ({ ...item, remaining: rgLimitRemaining(item.kind, item.value) })),
      pending: [],
      usage: rgUsage,
      reminders: [],
      marketing_blocked: rgRestrictions.some((item) => item.kind === 2),
      help: [],
    })
  }),
  http.post(`${base}/v1/admin/rg/users/:id/limits`, async ({ request }) => {
    const body = await request.json() as { tenant_id?: string; kind?: number; period?: number; value?: number | null }
    if (!body.tenant_id) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'tenant_id is required' } }, { status: 400 })
    if (!body.kind || !body.period) return HttpResponse.json({ error: { code: 'RG_INVALID_REQUEST', message: 'kind and period are required' } }, { status: 400 })
    if (rgRestrictions.some((item) => item.kind === 2)) return HttpResponse.json({ error: { code: 'RG_RESTRICTION_ACTIVE', message: 'user is self-excluded; limits cannot be changed' } }, { status: 409 })
    // 与后端一致的收紧口径：运营只能新增或调低限额；调高或移除被拒。
    const active = rgLimits.find((item) => item.kind === body.kind && item.period === body.period)
    if (body.value === null || body.value === undefined) {
      if (active) return HttpResponse.json({ error: { code: 'RG_ADMIN_RELAX_FORBIDDEN', message: 'an operator cannot remove an active limit' } }, { status: 409 })
      return HttpResponse.json({ error: { code: 'RG_INVALID_REQUEST', message: 'no limit is set to remove' } }, { status: 400 })
    }
    if (active && body.value > active.value) return HttpResponse.json({ error: { code: 'RG_ADMIN_RELAX_FORBIDDEN', message: 'an operator cannot raise an active limit' } }, { status: 409 })
    rgLimits = [...rgLimits.filter((item) => !(item.kind === body.kind && item.period === body.period)), { kind: body.kind, period: body.period, value: body.value }]
    return HttpResponse.json({ status: 'applied' })
  }),
  http.post(`${base}/v1/admin/rg/users/:id/cooling-off`, async ({ request }) => {
    const body = await request.json() as { tenant_id?: string; duration?: string; reason?: string }
    if (!body.tenant_id) return HttpResponse.json({ error: { code: 'INVALID_REQUEST', message: 'tenant_id is required' } }, { status: 400 })
    const hours = body.duration === '24h' ? 24 : body.duration === '7d' ? 168 : body.duration === '30d' ? 720 : 0
    if (!hours) return HttpResponse.json({ error: { code: 'RG_INVALID_REQUEST', message: 'duration must be one of 24h, 7d, 30d' } }, { status: 422 })
    const reason = (body.reason ?? '').trim()
    if (!reason) return HttpResponse.json({ error: { code: 'RG_INVALID_REQUEST', message: 'reason is required' } }, { status: 422 })
    const startsAt = new Date()
    const endsAt = new Date(startsAt.getTime() + hours * 3600 * 1000)
    const active = rgRestrictions.find((item) => item.ends_at === null || new Date(item.ends_at) > startsAt)
    if (active && (active.kind === 2 || active.ends_at === null || new Date(active.ends_at) >= endsAt)) {
      return HttpResponse.json({ error: { code: 'RG_RESTRICTION_ACTIVE', message: 'an active restriction cannot be shortened or lifted' } }, { status: 409 })
    }
    const restriction = { id: `RG-R-${rgRestrictions.length + 1}`, kind: 1, starts_at: startsAt.toISOString(), ends_at: endsAt.toISOString(), reason }
    rgRestrictions = [...rgRestrictions, restriction]
    return HttpResponse.json(restriction)
  }),
]
