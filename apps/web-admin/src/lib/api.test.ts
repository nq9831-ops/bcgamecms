import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'
import { server } from '../mocks/server'
import { ApiError, api, setToken } from './api'

const base = 'http://127.0.0.1:8085'

describe('api client', () => {
  it.each([
    [{ error: { code: 'FORBIDDEN', message: 'not allowed' } }, 'FORBIDDEN', 'not allowed'],
    [{ error: 'plain envelope' }, 'HTTP_403', 'plain envelope'],
    ['upstream text', 'HTTP_403', 'upstream text'],
  ])('normalizes backend error shape %#', async (payload, code, message) => {
    server.use(http.get(`${base}/v1/admin/diffs`, () => HttpResponse.json(payload, { status: 403 })))
    const promise = api.diffs({ tenant_id: 't1' })
    await expect(promise).rejects.toMatchObject<Partial<ApiError>>({ code, message, status: 403 })
  })

  it('clears the session and emits unauthorized on 401', async () => {
    setToken('expired')
    const events: string[] = []
    window.addEventListener('admin:unauthorized', () => events.push('unauthorized'))
    server.use(http.get(`${base}/v1/admin/metrics`, () => HttpResponse.json({ error: { code: 'UNAUTHORIZED', message: 'expired' } }, { status: 401 })))
    await expect(api.metrics()).rejects.toMatchObject({ status: 401 })
    expect(sessionStorage.getItem('admin-token')).toBeNull()
    expect(events).toEqual(['unauthorized'])
    window.removeEventListener('admin:unauthorized', () => events.push('unauthorized'))
  })

  it('does not let a stale 401 clear a newer session', async () => {
    setToken('old')
    let release!: () => void
    const gate = new Promise<void>((resolve) => { release = resolve })
    server.use(http.get(`${base}/v1/admin/metrics`, async () => {
      await gate
      return HttpResponse.json({ error: { code: 'UNAUTHORIZED', message: 'expired' } }, { status: 401 })
    }))
    const pending = api.metrics()
    setToken('new')
    release()
    await expect(pending).rejects.toMatchObject({ status: 401 })
    expect(sessionStorage.getItem('admin-token')).toBe('new')
  })

  it('sends the withdrawal approval contract', async () => {
    let payload: unknown
    server.use(http.post(`${base}/v1/admin/withdrawals/W-1/approve`, async ({ request }) => {
      payload = await request.json()
      return HttpResponse.json({ status: 'approved' })
    }))
    await api.approveWithdrawal('W-1', { tenant_id: 't1', operator_id: 'ops' })
    expect(payload).toEqual({ tenant_id: 't1', operator_id: 'ops' })
  })

  it('sends payout channel and operator and queries with the same scope', async () => {
    let payload: unknown
    let query = ''
    server.use(http.post(`${base}/v1/admin/withdrawals/W-1/payout`, async ({ request }) => {
      payload = await request.json()
      return HttpResponse.json({ id: 1, withdrawal_id: 'W-1', status: 1 })
    }))
    server.use(http.get(`${base}/v1/admin/withdrawals/W-1/payout`, ({ request }) => {
      query = new URL(request.url).search
      return HttpResponse.json({ id: 1, withdrawal_id: 'W-1', status: 1 })
    }))
    await api.payout('W-1', { tenant_id: 't1', channel: 'sandbox', operator_id: 'ops' })
    await api.payoutResult('W-1', { tenant_id: 't1', channel: 'sandbox', operator_id: 'ops' })
    expect(payload).toEqual({ tenant_id: 't1', channel: 'sandbox', operator_id: 'ops' })
    expect(query).toContain('tenant_id=t1')
    expect(query).toContain('channel=sandbox')
    expect(query).toContain('operator_id=ops')
  })

  it('sends the reconciliation close contract', async () => {
    let payload: unknown
    server.use(http.post(`${base}/v1/admin/recon/entries/7/close`, async ({ request }) => {
      payload = await request.json()
      return HttpResponse.json({ status: 'closed' })
    }))
    await api.closeRecon(7, { tenant_id: 't1', operator_id: 'ops', resolution: 'checked' })
    expect(payload).toEqual({ tenant_id: 't1', operator_id: 'ops', resolution: 'checked' })
  })

  it('normalizes the existing reconciliation array response', async () => {
    server.use(http.get(`${base}/v1/admin/recon/entries`, () => HttpResponse.json([{ id: 7, tenant_id: 't1' }])))
    await expect(api.reconEntries({ tenant_id: 't1' })).resolves.toEqual({ items: [{ id: 7, tenant_id: 't1' }], next_cursor: '' })
  })

  it('normalizes metric dictionary objects', async () => {
    server.use(http.get(`${base}/v1/admin/metrics`, () => HttpResponse.json({ ggr: { code: 'ggr', name: 'GGR' } })))
    await expect(api.metrics()).resolves.toMatchObject([{ code: 'ggr', name: 'GGR' }])
  })

  it('sends diff lifecycle actions with tenant scope', async () => {
    let payload: unknown
    server.use(http.post(`${base}/v1/admin/diffs/7/reject`, async ({ request }) => {
      payload = await request.json()
      return HttpResponse.json({ status: 'rejected' })
    }))
    await api.rejectDiff(7, { tenant_id: 't1', reason: 'duplicate' })
    expect(payload).toEqual({ tenant_id: 't1', reason: 'duplicate' })
  })

  it('manages risk rules through the admin contract', async () => {
    let payload: unknown
    server.use(http.post(`${base}/v1/admin/risk/rules`, async ({ request }) => {
      payload = await request.json()
      return HttpResponse.json({ id: 9, ...(payload as object) }, { status: 201 })
    }))
    server.use(http.delete(`${base}/v1/admin/risk/rules/9`, () => HttpResponse.json({ deleted: true })))
    server.use(http.patch(`${base}/v1/admin/risk/rules/9`, ({ request }) => {
      expect(new URL(request.url).searchParams.get('tenant_id')).toBe('t2')
      return HttpResponse.json({ id: 9, enabled: false })
    }))
    await api.createRiskRule({ tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', action: 2 })
    expect(payload).toMatchObject({ tenant_id: 't1', rule_type: 'amount', scene: 'withdraw' })
    await api.updateRiskRule(9, { enabled: false }, { tenant_id: 't2' })
    await expect(api.deleteRiskRule(9, { tenant_id: 't1' })).resolves.toEqual({ deleted: true })
  })

  it('normalizes RBAC list envelopes and sends role binding', async () => {
    server.use(http.get(`${base}/v1/admin/rbac/users`, () => HttpResponse.json({ items: [{ id: 1, username: 'ops', status: 1 }], next_cursor: '' })))
    server.use(http.post(`${base}/v1/admin/rbac/users/1/roles`, () => HttpResponse.json({ bound: true })))
    await expect(api.adminUsers({ tenant_id: 't1' })).resolves.toMatchObject([{ username: 'ops' }])
    await api.bindUserRole(1, { tenant_id: 't1', role_id: 2 })
  })

  it('reviews payee verification and loads KYC document blobs', async () => {
    setToken('admin-secret')
    let authorization = ''
    let kycQuery = ''
    server.use(http.post(`${base}/v1/admin/payees/PAYEE-1/review`, () => HttpResponse.json({ status: 'reviewed' })))
    server.use(http.get(`${base}/v1/admin/payees/verifications`, () => HttpResponse.json({ items: [], next_cursor: 'next-page' })))
    server.use(http.get(`${base}/v1/admin/kyc/K-1/files/front`, ({ request }) => {
      authorization = request.headers.get('authorization') ?? ''
      kycQuery = new URL(request.url).search
      return new HttpResponse(new Uint8Array([1, 2, 3]), { headers: { 'Content-Type': 'image/png' } })
    }))
    await api.reviewPayeeVerification('PAYEE-1', { tenant_id: 't1', approve: true })
    await expect(api.payeeVerifications({ tenant_id: 't1', status: 1 })).resolves.toMatchObject({ next_cursor: 'next-page' })
    const blob = await api.kycDocument('K-1', 'front', 't2')
    expect(blob.size).toBe(3)
    expect(authorization).toBe('Bearer admin-secret')
    expect(kycQuery).toContain('tenant_id=t2')
  })

  it('adds a bearer token and JSON content type for writes', async () => {
    setToken('secret')
    let authorization = ''
    let contentType = ''
    server.use(http.post(`${base}/v1/admin/tickets/t1/messages`, async ({ request }) => {
      authorization = request.headers.get('authorization') ?? ''
      contentType = request.headers.get('content-type') ?? ''
      return HttpResponse.json({ id: 1, body: 'hello' })
    }))
    await api.sendTicketMessage('t1', { sender_type: 2, body: 'hello', is_internal: false })
    expect(authorization).toBe('Bearer secret')
    expect(contentType).toContain('application/json')
  })

  it('sends the responsible gambling admin contract', async () => {
    let statusQuery = ''
    let limitPayload: unknown
    let coolingPayload: unknown
    server.use(http.get(`${base}/v1/admin/rg/users/u1`, ({ request }) => {
      statusQuery = new URL(request.url).search
      return HttpResponse.json({ currency: 'USDT', restrictions: [], limits: [], pending: [], usage: { deposits: 0, wagers: 0, net_minor: 0, loss_minor: 0, session_seconds: 0, daily_seconds: 0 }, reminders: [], marketing_blocked: false, help: [] })
    }))
    server.use(http.post(`${base}/v1/admin/rg/users/u1/limits`, async ({ request }) => {
      limitPayload = await request.json()
      return HttpResponse.json({ status: 'applied' })
    }))
    server.use(http.post(`${base}/v1/admin/rg/users/u1/cooling-off`, async ({ request }) => {
      coolingPayload = await request.json()
      return HttpResponse.json({ id: 'r1', kind: 1, starts_at: '2026-11-29T06:30:00Z', ends_at: '2026-12-06T06:30:00Z', reason: 'risk' })
    }))
    await api.rgUser('u1', 't2', 'USDT')
    expect(statusQuery).toContain('tenant_id=t2')
    expect(statusQuery).toContain('currency=USDT')
    await api.rgSetLimit('u1', { tenant_id: 't2', currency: 'USDT', kind: 1, period: 1, value: null })
    expect(limitPayload).toEqual({ tenant_id: 't2', currency: 'USDT', kind: 1, period: 1, value: null })
    await api.rgForceCooling('u1', { tenant_id: 't2', duration: '7d', reason: 'risk' })
    expect(coolingPayload).toEqual({ tenant_id: 't2', duration: '7d', reason: 'risk' })
  })
})
