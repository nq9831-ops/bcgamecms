// 访问令牌的轻量存储（W10 临时方案）。
// 生产应改为 HttpOnly Cookie + 刷新令牌轮换（09 §2.1），前端不持有 access_token；
// 此处用 sessionStorage 满足 Bearer 注入，关闭标签页即失效。

const STORAGE_KEY = 'bcgame.access_token'

let memoryToken: string | null = null

function safeStorage(): Storage | null {
  try {
    return typeof window === 'undefined' ? null : window.sessionStorage
  } catch {
    return null
  }
}

export function getAccessToken(): string | null {
  const storage = safeStorage()
  if (!storage) return memoryToken
  return storage.getItem(STORAGE_KEY) ?? memoryToken
}

export function setAccessToken(token: string | null): void {
  memoryToken = token
  const storage = safeStorage()
  if (!storage) return
  if (token === null) {
    storage.removeItem(STORAGE_KEY)
  } else {
    storage.setItem(STORAGE_KEY, token)
  }
}
