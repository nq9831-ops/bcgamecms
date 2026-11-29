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
    await api.createRiskRule({ tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', action: 2 })
    expect(payload).toMatchObject({ tenant_id: 't1', rule_type: 'amount', scene: 'withdraw' })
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
    server.use(http.post(`${base}/v1/admin/payees/PAYEE-1/review`, () => HttpResponse.json({ status: 'reviewed' })))
    server.use(http.get(`${base}/v1/admin/kyc/K-1/files/front`, ({ request }) => {
      authorization = request.headers.get('authorization') ?? ''
      return new HttpResponse(new Uint8Array([1, 2, 3]), { headers: { 'Content-Type': 'image/png' } })
    }))
    await api.reviewPayeeVerification('PAYEE-1', { tenant_id: 't1', approve: true })
    const blob = await api.kycDocument('K-1', 'front')
    expect(blob.size).toBe(3)
    expect(authorization).toBe('Bearer admin-secret')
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
})
