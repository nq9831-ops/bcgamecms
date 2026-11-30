import { describe, expect, it } from 'vitest'
import appSource from './App.tsx?raw'

const pageModules = [
  'DashboardPage',
  'OrdersPage',
  'DiffsPage',
  'GamesPage',
  'WithdrawalsPage',
  'ReconPage',
  'KycPage',
  'PayeesPage',
  'RiskPage',
  'RbacPage',
  'ReportsPage',
  'ResponsiblePage',
  'TicketsPage',
]

describe('Admin 路由拆包', () => {
  it('所有业务页面通过 lazy 动态加载', () => {
    for (const page of pageModules) {
      expect(appSource).toMatch(new RegExp(`lazy\\(\\s*\\(\\)\\s*=>\\s*import\\(['"]\\./pages/${page}['"]\\)\\.then`))
    }
    expect(appSource).not.toMatch(new RegExp(`import\\s*\\{[^}]*\\}\\s*from\\s*['"]\\./pages/(${pageModules.join('|')})['"]`))
  })

  it('路由外层提供 Suspense 加载回退', () => {
    expect(appSource).toMatch(/<Suspense[^>]*fallback=/)
    expect(appSource).toMatch(/正在加载页面/)
  })
})
