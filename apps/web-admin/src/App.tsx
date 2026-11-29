import { BrowserRouter, Route, Routes } from 'react-router-dom'
import { Layout } from './components/Layout'
import { DashboardPage } from './pages/DashboardPage'
import { DiffsPage } from './pages/DiffsPage'
import { GamesPage } from './pages/GamesPage'
import { KycPage } from './pages/KycPage'
import { LoginPage, ProtectedRoute, UnauthorizedRedirect } from './pages/LoginPage'
import { OrdersPage } from './pages/OrdersPage'
import { PayeesPage } from './pages/PayeesPage'
import { RbacPage } from './pages/RbacPage'
import { ReconPage } from './pages/ReconPage'
import { ReportsPage } from './pages/ReportsPage'
import { RiskPage } from './pages/RiskPage'
import { TicketsPage } from './pages/TicketsPage'
import { WithdrawalsPage } from './pages/WithdrawalsPage'

export default function App() {
  return <BrowserRouter><UnauthorizedRedirect /><Routes>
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
      <Route path="/rbac" element={<RbacPage />} />
      <Route path="/reports" element={<ReportsPage />} />
      <Route path="/tickets" element={<TicketsPage />} />
    </Route>
    <Route path="*" element={<LoginPage />} />
  </Routes></BrowserRouter>
}
