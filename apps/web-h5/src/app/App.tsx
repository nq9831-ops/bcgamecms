import { useState } from 'react'
import { BalancePill } from '../components/BalancePill'
import { Button } from '../components/Button'
import { OddsButton, type BetSide } from '../components/OddsButton'

export default function App() {
  const [selected, setSelected] = useState<BetSide>('banker')
  const [theme, setTheme] = useState<'dark' | 'light'>('dark')

  const toggleTheme = () => {
    const next = theme === 'dark' ? 'light' : 'dark'
    setTheme(next)
    document.documentElement.setAttribute('data-theme', next)
  }

  return (
    <div className="mx-auto max-w-md px-4 py-6">
      <header className="mb-6 flex items-center justify-between">
        <h1 className="text-[22px] font-bold text-ink">游戏大厅</h1>
        <div className="flex items-center gap-2">
          <BalancePill amount="1,234.56" currency="CNY" />
          <button
            type="button"
            aria-label="切换明暗主题"
            onClick={toggleTheme}
            className="rounded-control border border-separator px-3 py-1.5 text-[13px] text-ink-2 hover:bg-surface-2"
          >
            {theme === 'dark' ? '浅色' : '深色'}
          </button>
        </div>
      </header>

      <section className="mb-6 rounded-card bg-surface p-4">
        <h2 className="mb-3 text-[17px] font-semibold text-ink">
          真人桌台 · 限红 ¥10–¥50,000
        </h2>
        <div className="mb-3 flex items-baseline gap-2">
          <span className="font-num text-[28px] font-bold text-ink">00:12</span>
          <span className="text-[13px] text-ink-3">封盘倒计时</span>
        </div>
        <div className="grid grid-cols-3 gap-3">
          <OddsButton
            side="banker"
            odds="1.95"
            selected={selected === 'banker'}
            onClick={() => setSelected('banker')}
          />
          <OddsButton
            side="player"
            odds="2.05"
            selected={selected === 'player'}
            onClick={() => setSelected('player')}
          />
          <OddsButton
            side="tie"
            odds="8.00"
            selected={selected === 'tie'}
            onClick={() => setSelected('tie')}
          />
        </div>
      </section>

      <section className="mb-6 flex flex-col gap-3">
        <Button variant="primary">确认投注 ¥200</Button>
        <Button variant="secondary">次要操作</Button>
        <Button variant="ghost">幽灵按钮</Button>
        <Button variant="danger">危险操作</Button>
      </section>

      <footer className="text-center text-[12px] text-ink-3">
        设计令牌冒烟页 —— 暗色优先（03 §10），明暗切换验证双主题
      </footer>
    </div>
  )
}
