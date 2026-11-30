import { useCallback, useEffect, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import type { AdminUser, Permission, Role } from '../lib/types'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, StateBlock } from '../components/UI'

export function RbacPage() {
  const { tenant, setTenant } = useTenant()
  const [users, setUsers] = useState<AdminUser[]>([])
  const [roles, setRoles] = useState<Role[]>([])
  const [permissions, setPermissions] = useState<Permission[]>([])
  const [userId, setUserId] = useState('')
  const [roleId, setRoleId] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const load = useCallback(async () => {
    setError('')
    try { const [u, r, p] = await Promise.all([api.adminUsers({ tenant_id: tenant }), api.roles({ tenant_id: tenant }), api.permissions()]); setUsers(u); setRoles(r); setPermissions(p) }
    catch (cause) { setError(errorMessage(cause)) }
  }, [tenant])
  // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
  useEffect(() => { void load() }, [load])

  async function bind(unbind = false) {
    if (!userId || (!unbind && !roleId)) return
    setBusy(true); setError(''); setNotice('')
    try {
      if (unbind) await api.unbindUserRole(Number(userId), Number(roleId), { tenant_id: tenant })
      else await api.bindUserRole(Number(userId), { tenant_id: tenant, role_id: Number(roleId) })
      setNotice(unbind ? '角色已解绑' : '角色已绑定'); await load()
    } catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  return <><PageHeader title="权限管理" subtitle="管理员账号 · 角色绑定 · 权限字典 · bootstrap 超级管理员" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><button className="button primary">查询</button></form></section>
    <section className="panel"><h2>角色绑定</h2><div className="filter-bar"><label>管理员<select value={userId} onChange={(event) => setUserId(event.target.value)}><option value="">选择</option>{users.map((user) => <option key={user.id} value={user.id}>{user.username}</option>)}</select></label><label>角色<select value={roleId} onChange={(event) => setRoleId(event.target.value)}><option value="">选择</option>{roles.map((role) => <option key={role.id} value={role.id}>{role.name}</option>)}</select></label><button className="button primary" disabled={busy} onClick={() => void bind()}>绑定</button><button className="button secondary" disabled={busy} onClick={() => void bind(true)}>解绑</button></div></section>
    <section className="panel"><h2>管理员</h2><StateBlock loading={false} error="" empty={!users.length}><div className="table-wrap"><table><thead><tr><th>ID</th><th>用户名</th><th>状态</th><th>角色</th></tr></thead><tbody>{users.map((user) => <tr key={user.id}><td>{user.id}</td><td>{user.username}</td><td>{user.status}</td><td>{user.roles?.map((role) => role.name).join(', ') || '—'}</td></tr>)}</tbody></table></div></StateBlock></section>
    <section className="panel"><h2>权限字典（{permissions.length}）</h2><div className="chip-list">{permissions.map((permission) => <code key={permission.code}>{permission.code}</code>)}</div></section></>
}
