import { useCallback, useState } from 'react'
import { DEFAULT_TENANT_ID } from './api'

const TENANT_KEY = 'admin-tenant'

function initialTenant(): string {
  return sessionStorage.getItem(TENANT_KEY)?.trim() || DEFAULT_TENANT_ID
}

/**
 * 管理端租户筛选的唯一来源：翻页、刷新和写操作共用同一租户，
 * 并在当前会话内记住最近一次选择。
 */
export function useTenant() {
  const [tenant, setTenantState] = useState(initialTenant)
  const setTenant = useCallback((value: string) => {
    setTenantState(value)
    const trimmed = value.trim()
    if (trimmed) sessionStorage.setItem(TENANT_KEY, trimmed)
  }, [])
  return { tenant, setTenant }
}
