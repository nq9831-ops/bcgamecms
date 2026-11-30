import { NavLink, Outlet, useNavigate } from 'react-router-dom'
import { clearToken } from '../lib/api'

const links = [
  ['/', '总览'], ['/orders', '订单'], ['/diffs', '差异池'], ['/withdrawals', '提现'],
  ['/recon', '对账'], ['/kyc', 'KYC'], ['/payees', '收款验证'], ['/risk', '风控'], ['/rg', '负责任博彩'], ['/rbac', '权限'], ['/reports', '报表'], ['/tickets', '工单'], ['/games', '游戏开关'],
]

export function Layout() {
  const navigate = useNavigate()
  return <div className="app-shell">
    <aside className="sidebar">
      <div className="brand"><span className="brand-mark">BC</span><div><strong>BC GAME</strong><small>运营控制台</small></div></div>
      <nav aria-label="主导航">{links.map(([to, label]) => <NavLink key={to} to={to} end={to === '/'}>{label}</NavLink>)}</nav>
      <div className="sidebar-foot"><span className="live-dot" />ADMIN API<span className="env">LOCAL</span></div>
    </aside>
    <div className="workspace">
      <header className="topbar"><div><span className="muted">运营工作区</span><span className="crumb">/</span><strong>实时审核与资金运营</strong></div><button className="button ghost" onClick={() => { clearToken(); navigate('/login') }}>退出登录</button></header>
      <main><Outlet /></main>
    </div>
  </div>
}
