import { useEffect, useState, type FormEvent } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router-dom'
import { api, clearToken, errorMessage, getToken, setToken } from '../lib/api'

export function LoginPage() {
  const [token, setTokenValue] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const navigate = useNavigate()
  const location = useLocation()
  const returnTo = (location.state as { from?: string } | null)?.from ?? '/'

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (!token.trim()) { setError('请输入 Admin Token'); return }
    setBusy(true)
    setError('')
    setToken(token.trim())
    try {
      await api.metrics()
      navigate(returnTo, { replace: true })
    } catch (cause) {
      clearToken()
      setError(errorMessage(cause))
    } finally {
      setBusy(false)
    }
  }

  return <main className="login-page">
    <section className="login-card">
      <div className="brand"><span className="brand-mark">BC</span><div><strong>BC GAME</strong><small>运营控制台</small></div></div>
      <p className="eyebrow">SECURE OPERATIONS</p>
      <h1>运营后台</h1>
      <p className="muted">使用管理员 Token 登录。凭证仅保存在当前浏览器会话中。</p>
      <form onSubmit={submit}>
        <label htmlFor="token">Admin Token</label>
        <input id="token" type="password" value={token} onChange={(event) => setTokenValue(event.target.value)} autoComplete="current-password" placeholder="输入 Bearer Token" autoFocus />
        {error && <p className="form-error" role="alert">{error}</p>}
        <button className="button primary wide" disabled={busy}>{busy ? '验证中…' : '登录后台'}</button>
      </form>
      <p className="login-foot">Authorization: Bearer &lt;token&gt; · 任意 401 将自动退出</p>
    </section>
  </main>
}

export function ProtectedRoute({ children }: { children: React.ReactNode }) {
  const location = useLocation()
  return getToken() ? children : <Navigate to="/login" replace state={{ from: location.pathname }} />
}

export function UnauthorizedRedirect() {
  const navigate = useNavigate()
  useEffect(() => {
    const redirect = () => navigate('/login', { replace: true })
    window.addEventListener('admin:unauthorized', redirect)
    return () => window.removeEventListener('admin:unauthorized', redirect)
  }, [navigate])
  return null
}
