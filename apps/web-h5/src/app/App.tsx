import { useState } from 'react'
import { BalancePill } from '../components/BalancePill'
import { Button } from '../components/Button'
import { OddsButton, type BetSide } from '../components/OddsButton'
import { t } from '../lib/i18n'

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
        <h1 className="text-[22px] font-bold text-ink">{t('lobby.title')}</h1>
        <div className="flex items-center gap-2">
          <BalancePill amountMinor={123456} currency="CNY" />
          <button
            type="button"
            aria-label={t('theme.toggle')}
            onClick={toggleTheme}
            className="rounded-control border border-separator px-3 py-1.5 text-[13px] text-ink-2 hover:bg-surface-2"
          >
            {theme === 'dark' ? t('theme.toLight') : t('theme.toDark')}
          </button>
        </div>
      </header>

      <section className="mb-6 rounded-card bg-surface p-4">
        <h2 className="mb-3 text-[17px] font-semibold text-ink">{t('table.limit')}</h2>
        <div className="mb-3 flex items-baseline gap-2">
          <span className="font-num text-[28px] font-bold text-ink">00:12</span>
          <span className="text-[13px] text-ink-3">{t('countdown.label')}</span>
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
        <Button variant="primary">{t('bet.confirm', { amount: '¥200' })}</Button>
        <Button variant="secondary">{t('button.secondary')}</Button>
        <Button variant="ghost">{t('button.ghost')}</Button>
        <Button variant="danger">{t('button.danger')}</Button>
      </section>
    </div>
  )
}
