import { lazy, Suspense, type ReactNode } from 'react'
import { Route, Routes } from 'react-router-dom'
import { AppLayout } from './layout/AppLayout'
import { RequireAuth } from './RequireAuth'

// 路由级代码分割（03 §11）：每个页面独立 chunk。
const LobbyPage = lazy(() => import('../features/lobby/LobbyPage'))
const SearchPage = lazy(() => import('../features/lobby/SearchPage'))
const GameDetailPage = lazy(() => import('../features/game/GameDetailPage'))
const TablePage = lazy(() => import('../features/game/TablePage'))
const WalletPage = lazy(() => import('../features/wallet/WalletPage'))
const DepositPage = lazy(() => import('../features/wallet/DepositPage'))
const WithdrawPage = lazy(() => import('../features/wallet/WithdrawPage'))
const PayeesPage = lazy(() => import('../features/wallet/PayeesPage'))
const RecordsPage = lazy(() => import('../features/records/RecordsPage'))
const PromoPage = lazy(() => import('../features/promo/PromoPage'))
const ProfilePage = lazy(() => import('../features/profile/ProfilePage'))
const AgentPage = lazy(() => import('../features/agent/AgentPage'))
const LoginPage = lazy(() => import('../features/auth/AuthPage').then((module) => ({ default: module.LoginPage })))
const RegisterPage = lazy(() => import('../features/auth/AuthPage').then((module) => ({ default: module.RegisterPage })))
const KycPage = lazy(() => import('../features/kyc/KycPage'))
const SecurityPage = lazy(() => import('../features/security/SecurityPage'))
const ResponsiblePage = lazy(() => import('../features/responsible/ResponsiblePage'))
const NotFoundPage = lazy(() => import('./NotFoundPage'))

// 内联骨架（不引用 src/components，第一波共享组件由并行成员提供）。
function RouteSkeleton() {
  return (
    <div aria-hidden="true" className="space-y-3 pt-4">
      <div className="h-6 w-1/2 rounded-control bg-surface-2" />
      <div className="h-24 rounded-card bg-surface-2" />
      <div className="h-24 rounded-card bg-surface-2" />
    </div>
  )
}

function page(node: ReactNode) {
  return <Suspense fallback={<RouteSkeleton />}>{node}</Suspense>
}

export function AppRoutes() {
  return (
    <Routes>
      <Route path="/login" element={page(<LoginPage />)} />
      <Route path="/register" element={page(<RegisterPage />)} />
      <Route element={<AppLayout />}>
        <Route path="/" element={page(<LobbyPage />)} />
        <Route path="/search" element={page(<SearchPage />)} />
        <Route path="/game/:id" element={page(<GameDetailPage />)} />
        <Route path="/table/:id" element={page(<TablePage />)} />
        <Route element={<RequireAuth />}>
          <Route path="/wallet" element={page(<WalletPage />)} />
          <Route path="/wallet/deposit" element={page(<DepositPage />)} />
          <Route path="/wallet/withdraw" element={page(<WithdrawPage />)} />
          <Route path="/wallet/payees" element={page(<PayeesPage />)} />
          <Route path="/kyc" element={page(<KycPage />)} />
          <Route path="/security" element={page(<SecurityPage />)} />
          <Route path="/responsible" element={page(<ResponsiblePage />)} />
        </Route>
        <Route path="/profile" element={page(<ProfilePage />)} />
        <Route path="/records" element={page(<RecordsPage />)} />
        <Route path="/promo" element={page(<PromoPage />)} />
        <Route path="/agent" element={page(<AgentPage />)} />
        <Route path="*" element={page(<NotFoundPage />)} />
      </Route>
    </Routes>
  )
}
