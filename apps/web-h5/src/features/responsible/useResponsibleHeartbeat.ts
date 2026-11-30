// 负责任博彩心跳：登录后且页面可见时每 60s 调一次 /v1/rg/activity，累计在线时长
// 并取回未确认提醒。session_id 存 sessionStorage（每标签页一个），字符集受限以
// 满足网关校验。单次失败静默忽略，等待下一拍，不打断用户。
import { useEffect, useState } from 'react'
import { api } from '../../lib/api'
import type { ResponsibleReminder } from '../../lib/api'
import { getAccessToken } from '../../lib/api/http/token'

export const RESPONSIBLE_HEARTBEAT_INTERVAL_MS = 60_000
const SESSION_KEY = 'bcgame.rg.session_id'

function newSessionId(): string {
  const raw = globalThis.crypto?.randomUUID?.() ?? `rg-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
  // 网关只接受 [A-Za-z0-9_-]，去掉 UUID 的连字符以外的非法字符。
  return raw.replace(/[^A-Za-z0-9_-]/g, '').slice(0, 64) || `rg-${Date.now()}`
}

function getSessionId(): string {
  try {
    const existing = window.sessionStorage.getItem(SESSION_KEY)
    if (existing) return existing
    const id = newSessionId()
    window.sessionStorage.setItem(SESSION_KEY, id)
    return id
  } catch {
    return newSessionId()
  }
}

/**
 * 返回当前未确认提醒。intervalMs 仅供测试缩短间隔；生产固定 60s。
 * 登录态与可见性在每拍内检查，登录/登出无需重挂载即可生效。
 */
export function useResponsibleHeartbeat(intervalMs = RESPONSIBLE_HEARTBEAT_INTERVAL_MS): ResponsibleReminder[] {
  const [reminders, setReminders] = useState<ResponsibleReminder[]>([])

  useEffect(() => {
    let cancelled = false

    const beat = async () => {
      if (!getAccessToken()) {
        setReminders((prev) => (prev.length === 0 ? prev : []))
        return
      }
      if (document.visibilityState !== 'visible') return
      try {
        const next = await api.responsible.activity(getSessionId())
        if (!cancelled) setReminders(next)
      } catch {
        // 心跳失败不展示错误，下一拍重试。
      }
    }

    void beat()
    const timer = window.setInterval(() => void beat(), intervalMs)
    const onVisibility = () => {
      if (document.visibilityState === 'visible') void beat()
    }
    document.addEventListener('visibilitychange', onVisibility)

    return () => {
      cancelled = true
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [intervalMs])

  return reminders
}