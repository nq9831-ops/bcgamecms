import type { AdminUser, Bet, DailyReport, Deposit, Diff, GameCatalogItem, Kyc, Metric, Page, Payout, PayeeVerification, Permission, Query, ReconEntry, RgCoolingDuration, RgLimitKind, RgLimitPeriod, RgRestriction, RgStatus, RiskRule, Role, Ticket, TicketMessage, Withdrawal } from './types'

const BASE = (import.meta.env.VITE_ADMIN_API_BASE || 'http://127.0.0.1:8085').replace(/\/+$/, '')
const TOKEN_KEY = 'admin-token'

// 控制端目前没有操作员-租户身份来源，未提供租户筛选时使用服务端种子租户。
export const DEFAULT_TENANT_ID = 't1'

export class ApiError extends Error {
  constructor(public code: string, message: string, public status: number) {
    super(message)
    this.name = 'ApiError'
  }
}

export function getToken() {
  return sessionStorage.getItem(TOKEN_KEY)
}

export function setToken(token: string) {
  sessionStorage.setItem(TOKEN_KEY, token)
}

export function clearToken() {
  sessionStorage.removeItem(TOKEN_KEY)
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

export function normalizeError(status: number, body: unknown): ApiError {
  if (record(body) && record(body.error)) {
    return new ApiError(String(body.error.code ?? `HTTP_${status}`), String(body.error.message ?? '请求失败'), status)
  }
  if (record(body) && typeof body.error === 'string') {
    return new ApiError(`HTTP_${status}`, body.error, status)
  }
  if (typeof body === 'string' && body.trim()) return new ApiError(`HTTP_${status}`, body, status)
  return new ApiError(`HTTP_${status}`, '请求失败', status)
}

async function request<T>(method: 'GET' | 'POST' | 'PATCH' | 'DELETE', path: string, options: { query?: Query; body?: unknown; formData?: FormData; signal?: AbortSignal } = {}): Promise<T> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(options.query ?? {})) {
    if (value !== undefined && value !== '') params.set(key, String(value))
  }
  const token = getToken()
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (token) headers.Authorization = `Bearer ${token}`
  if (options.body !== undefined) headers['Content-Type'] = 'application/json'
  let response: Response
  try {
    response = await fetch(`${BASE}${path}${params.size ? `?${params}` : ''}`, {
      method,
      headers,
      body: options.formData ?? (options.body === undefined ? undefined : JSON.stringify(options.body)),
      signal: options.signal,
    })
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error
    throw new ApiError('NETWORK_ERROR', '无法连接管理服务，请检查网络或 API 地址', 0)
  }
  if (response.status === 401) {
    if (getToken() === token) {
      clearToken()
      window.dispatchEvent(new Event('admin:unauthorized'))
    }
  }
  if (response.status === 204) return undefined as T
  const text = await response.text()
  let body: unknown = text
  try { body = text ? JSON.parse(text) : null } catch { /* plain-text error envelope */ }
  if (!response.ok) throw normalizeError(response.status, body)
  return body as T
}

const get = <T>(path: string, query?: Query, signal?: AbortSignal) => request<T>('GET', path, { query, signal })
const post = <T>(path: string, body?: unknown) => request<T>('POST', path, { body })
const patch = <T>(path: string, body?: unknown, query?: Query) => request<T>('PATCH', path, { body, query })
const del = <T>(path: string, query?: Query) => request<T>('DELETE', path, { query })

async function requestBlob(path: string, query?: Query): Promise<Blob> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value !== undefined && value !== '') params.set(key, String(value))
  }
  const token = getToken()
  const response = await fetch(`${BASE}${path}${params.size ? `?${params}` : ''}`, { headers: { Accept: 'image/*', ...(token ? { Authorization: `Bearer ${token}` } : {}) } })
  if (response.status === 401 && getToken() === token) {
    clearToken()
    window.dispatchEvent(new Event('admin:unauthorized'))
  }
  if (!response.ok) throw normalizeError(response.status, await response.text())
  return response.blob()
}

export const api = {
  games: (query: Query) => get<Page<GameCatalogItem>>('/v1/admin/games', query),
  setGameDisplay: (id: string, body: { tenant_id: string; enabled: boolean }) => patch<GameCatalogItem>(`/v1/admin/games/${encodeURIComponent(id)}/display`, body),
  setGameAccepting: (id: string, body: { tenant_id: string; accepting: boolean }) => patch<GameCatalogItem>(`/v1/admin/games/${encodeURIComponent(id)}/accepting`, body),
  metrics: async () => {
    const value = await get<Metric[] | { items?: Metric[] } | Record<string, Metric>>('/v1/admin/metrics')
    if (Array.isArray(value)) return value
    if (!record(value)) return []
    if (Array.isArray(value.items)) return value.items
    return Object.values(value)
  },
  daily: (query: Query) => get<DailyReport>('/v1/admin/reports/daily', query),
  deposits: (query: Query, signal?: AbortSignal) => get<Page<Deposit>>('/v1/admin/deposits', query, signal),
  withdrawals: (query: Query, signal?: AbortSignal) => get<Page<Withdrawal>>('/v1/admin/withdrawals', query, signal),
  bets: (query: Query, signal?: AbortSignal) => get<Page<Bet>>('/v1/admin/bets', query, signal),
  diffs: (query: Query, signal?: AbortSignal) => get<Page<Diff>>('/v1/admin/diffs', query, signal),
  requestDiffCredit: (id: number, body: { tenant_id: string }) => post(`/v1/admin/diffs/${id}/request-credit`, body),
  approveDiffCredit: (id: number, body: { tenant_id: string }) => post(`/v1/admin/diffs/${id}/approve-credit`, body),
  rejectDiff: (id: number, body: { tenant_id: string; reason: string }) => post(`/v1/admin/diffs/${id}/reject`, body),
  closeDiff: (id: number, body: { tenant_id: string; resolution: string }) => post(`/v1/admin/diffs/${id}/close`, body),
  kyc: (query: Query, signal?: AbortSignal) => get<Page<Kyc>>('/v1/admin/kyc', query, signal),
  kycDocument: (id: string, kind: 'front' | 'back' | 'selfie', tenantID: string) => requestBlob(`/v1/admin/kyc/${encodeURIComponent(id)}/files/${kind}`, { tenant_id: tenantID }),
  approveKyc: (id: string) => post(`/v1/admin/kyc/${encodeURIComponent(id)}/approve`),
  rejectKyc: (id: string, body: { code: string; note: string }) => post(`/v1/admin/kyc/${encodeURIComponent(id)}/reject`, body),
  reconEntries: async (query: Query) => {
    const value = await get<Page<ReconEntry> | ReconEntry[]>('/v1/admin/recon/entries', query)
    return Array.isArray(value) ? { items: value, next_cursor: '' } : value
  },
  importRecon: (formData: FormData) => request<{ batch_id: string }>('POST', '/v1/admin/recon/batches/import', { formData }),
  closeRecon: (id: number, body: { tenant_id: string; operator_id: string; resolution: string }) => post(`/v1/admin/recon/entries/${id}/close`, body),
  approveWithdrawal: (id: string, body: { tenant_id: string; operator_id: string }) => post(`/v1/admin/withdrawals/${encodeURIComponent(id)}/approve`, body),
  rejectWithdrawal: (id: string, body: { tenant_id: string; reject_code: string; reject_note: string }) => post(`/v1/admin/withdrawals/${encodeURIComponent(id)}/reject`, body),
  payout: (id: string, body: { tenant_id: string; channel: string; operator_id: string }) => post<Payout>(`/v1/admin/withdrawals/${encodeURIComponent(id)}/payout`, body),
  payoutResult: (id: string, query: Query) => get<Payout>(`/v1/admin/withdrawals/${encodeURIComponent(id)}/payout`, query),
  tickets: (query: Query) => get<Page<Ticket>>('/v1/admin/tickets', query),
  ticket: (id: string, query?: Query) => get<Ticket>(`/v1/admin/tickets/${encodeURIComponent(id)}`, query),
  updateTicket: (id: string, status: number) => request<Ticket>('PATCH', `/v1/admin/tickets/${encodeURIComponent(id)}`, { body: { status } }),
  sendTicketMessage: (id: string, body: { sender_type: number; body: string; is_internal: boolean }) => post<TicketMessage>(`/v1/admin/tickets/${encodeURIComponent(id)}/messages`, body),
  riskRules: (query: Query) => get<RiskRule[]>('/v1/admin/risk/rules', query),
  createRiskRule: (body: Partial<RiskRule> & { tenant_id: string }) => post<RiskRule>('/v1/admin/risk/rules', body),
  updateRiskRule: (id: number, body: Partial<RiskRule>, query: Query) => patch<RiskRule>(`/v1/admin/risk/rules/${id}`, body, query),
  deleteRiskRule: (id: number, query: Query) => del<{ deleted: boolean }>(`/v1/admin/risk/rules/${id}`, query),
  adminUsers: async (query: Query) => (await get<Page<AdminUser>>('/v1/admin/rbac/users', query)).items,
  roles: async (query: Query) => (await get<Page<Role>>('/v1/admin/rbac/roles', query)).items,
  permissions: async () => (await get<Page<Permission>>('/v1/admin/rbac/permissions')).items,
  bindUserRole: (id: number, body: { tenant_id: string; role_id: number }) => post(`/v1/admin/rbac/users/${id}/roles`, body),
  unbindUserRole: (id: number, roleId: number, query: Query) => del(`/v1/admin/rbac/users/${id}/roles/${roleId}`, query),
  payeeVerifications: (query: Query, signal?: AbortSignal) => get<{ items: PayeeVerification[]; next_cursor: string }>('/v1/admin/payees/verifications', query, signal),
  reviewPayeeVerification: (id: string, body: { tenant_id: string; approve: boolean; reject_code?: string }) => post(`/v1/admin/payees/${encodeURIComponent(id)}/review`, body),
  // 负责任博彩：GET 状态（tenant_id 必填，currency 缺省 CNY）；写操作即时生效，
  // body 只允许后端声明的字段（服务端 DisallowUnknownFields）。
  rgUser: (id: string, tenantID: string, currency?: string) => get<RgStatus>(`/v1/admin/rg/users/${encodeURIComponent(id)}`, { tenant_id: tenantID, currency }),
  rgSetLimit: (id: string, body: { tenant_id: string; currency: string; kind: RgLimitKind; period: RgLimitPeriod; value: number | null }) => post<{ status: string }>(`/v1/admin/rg/users/${encodeURIComponent(id)}/limits`, body),
  rgForceCooling: (id: string, body: { tenant_id: string; duration: RgCoolingDuration; reason: string }) => post<RgRestriction>(`/v1/admin/rg/users/${encodeURIComponent(id)}/cooling-off`, body),
}

export function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : '操作失败，请稍后重试'
}
