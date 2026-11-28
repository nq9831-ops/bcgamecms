import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { t } from '../lib/i18n'
import App from './App'

describe('App 骨架', () => {
  it('首页渲染 TabBar 五项与大厅标题', async () => {
    render(<App />)

    // TabBar 五项（nav.lobby / wallet / records / promo / profile）
    for (const label of [
      t('nav.lobby'),
      t('nav.wallet'),
      t('nav.records'),
      t('nav.promo'),
      t('nav.profile'),
    ]) {
      expect(screen.getByRole('link', { name: label })).toBeInTheDocument()
    }

    // 懒加载的大厅页标题
    expect(
      await screen.findByRole('heading', { level: 1, name: t('page.lobby') }),
    ).toBeInTheDocument()
  })
})
