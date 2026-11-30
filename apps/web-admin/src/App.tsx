import { lazy, Suspense } from 'react'
import { BrowserRouter, Route, Routes } from 'react-router-dom'
import { Layout } from './components/Layout'
import { LoginPage, ProtectedRoute, UnauthorizedRedirect } from './pages/LoginPage'

const DashboardPage = lazy(() => import('./pages/DashboardPage').then((module) => ({ default: module.DashboardPage })))
const DiffsPage = lazy(() => import('./pages/DiffsPage').then((module) => ({ default: module.DiffsPage })))
const GamesPage = lazy(() => import('./pages/GamesPage').then((module) => ({ default: module.GamesPage })))
const KycPage = lazy(() => import('./pages/KycPage').then((module) => ({ default: module.KycPage })))
const OrdersPage = lazy(() => import('./pages/OrdersPage').then((module) => ({ default: module.OrdersPage })))
const PayeesPage = lazy(() => import('./pages/PayeesPage').then((module) => ({ default: module.PayeesPage })))
const RbacPage = lazy(() => import('./pages/RbacPage').then((module) => ({ default: module.RbacPage })))
const ReconPage = lazy(() => import('./pages/ReconPage').then((module) => ({ default: module.ReconPage })))
const ReportsPage = lazy(() => import('./pages/ReportsPage').then((module) => ({ default: module.ReportsPage })))
const ResponsiblePage = lazy(() => import('./pages/ResponsiblePage').then((module) => ({ default: module.ResponsiblePage })))
const RiskPage = lazy(() => import('./pages/RiskPage').then((module) => ({ default: module.RiskPage })))
const TicketsPage = lazy(() => import('./pages/TicketsPage').then((module) => ({ default: module.TicketsPage })))
const WithdrawalsPage = lazy(() => import('./pages/WithdrawalsPage').then((module) => ({ default: module.WithdrawalsPage })))

export default function App() {
  return <BrowserRouter><UnauthorizedRedirect /><Suspense fallback={<div className="state" role="status">正在加载页面…</div>}><Routes>
    <Route path="/login" element={<LoginPage />} />
    <Route element={<ProtectedRoute><Layout /></ProtectedRoute>}>
      <Route index element={<DashboardPage />} />
      <Route path="/orders" element={<OrdersPage />} />
      <Route path="/diffs" element={<DiffsPage />} />
      <Route path="/games" element={<GamesPage />} />
      <Route path="/withdrawals" element={<WithdrawalsPage />} />
      <Route path="/recon" element={<ReconPage />} />
      <Route path="/kyc" element={<KycPage />} />
      <Route path="/payees" element={<PayeesPage />} />
      <Route path="/risk" element={<RiskPage />} />
      <Route path="/rg" element={<ResponsiblePage />} />
      <Route path="/rbac" element={<RbacPage />} />
      <Route path="/reports" element={<ReportsPage />} />
      <Route path="/tickets" element={<TicketsPage />} />
    </Route>
    <Route path="*" element={<LoginPage />} />
  </Routes></Suspense></BrowserRouter>
}
