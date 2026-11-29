const ACCESS_KEY = 'bcgame.access_token'
const REFRESH_KEY = 'bcgame.refresh_token'

let memoryAccessToken: string | null = null
let memoryRefreshToken: string | null = null

function safeStorage(): Storage | null {
  try {
    return typeof window === 'undefined' ? null : window.sessionStorage
  } catch {
    return null
  }
}

export function getAccessToken(): string | null {
  const storage = safeStorage()
  if (!storage) return memoryAccessToken
  return storage.getItem(ACCESS_KEY) ?? memoryAccessToken
}

export function getRefreshToken(): string | null {
  const storage = safeStorage()
  if (!storage) return memoryRefreshToken
  return storage.getItem(REFRESH_KEY) ?? memoryRefreshToken
}

export function setAccessToken(token: string | null): void {
  memoryAccessToken = token
  const storage = safeStorage()
  if (!storage) return
  if (token === null) storage.removeItem(ACCESS_KEY)
  else storage.setItem(ACCESS_KEY, token)
}

export function setRefreshToken(token: string | null): void {
  memoryRefreshToken = token
  const storage = safeStorage()
  if (!storage) return
  if (token === null) storage.removeItem(REFRESH_KEY)
  else storage.setItem(REFRESH_KEY, token)
}

export function setSessionTokens(accessToken: string, refreshToken: string | null): void {
  setAccessToken(accessToken)
  setRefreshToken(refreshToken)
}

export function clearSession(): void {
  setAccessToken(null)
  setRefreshToken(null)
}
