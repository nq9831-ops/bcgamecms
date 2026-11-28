import type { Bet, DailyReport, Deposit, Diff, Kyc, Metric, Page, Payout, Query, ReconEntry, Ticket, TicketMessage, Withdrawal } from './types'

const BASE = (import.meta.env.VITE_ADMIN_API_BASE || 'http://127.0.0.1:8085').replace(/\/+$/, '')
const TOKEN_KEY = 'admin-token'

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

async function request<T>(method: 'GET' | 'POST' | 'PATCH', path: string, options: { query?: Query; body?: unknown; formData?: FormData } = {}): Promise<T> {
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
    })
  } catch {
    throw new ApiError('NETWORK_ERROR', '无法连接管理服务，请检查网络或 API 地址', 0)
  }
  if (response.status === 401) {
    clearToken()
    window.dispatchEvent(new Event('admin:unauthorized'))
  }
  if (response.status === 204) return undefined as T
  const text = await response.text()
  let body: unknown = text
  try { body = text ? JSON.parse(text) : null } catch { /* plain-text error envelope */ }
  if (!response.ok) throw normalizeError(response.status, body)
  return body as T
}

const get = <T>(path: string, query?: Query) => request<T>('GET', path, { query })
const post = <T>(path: string, body?: unknown) => request<T>('POST', path, { body })

export const api = {
  metrics: async () => {
    const value = await get<Metric[] | { items?: Metric[] } | Record<string, Metric>>('/v1/admin/metrics')
    if (Array.isArray(value)) return value
    if (!record(value)) return []
    if (Array.isArray(value.items)) return value.items
    return Object.values(value)
  },
  daily: (query: Query) => get<DailyReport>('/v1/admin/reports/daily', query),
  deposits: (query: Query) => get<Page<Deposit>>('/v1/admin/deposits', query),
  withdrawals: (query: Query) => get<Page<Withdrawal>>('/v1/admin/withdrawals', query),
  bets: (query: Query) => get<Page<Bet>>('/v1/admin/bets', query),
  diffs: (query: Query) => get<Page<Diff>>('/v1/admin/diffs', query),
  kyc: (query: Query) => get<Page<Kyc>>('/v1/admin/kyc', query),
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
}

export function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : '操作失败，请稍后重试'
}
