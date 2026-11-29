import { useCallback, useEffect, useState } from 'react'
import { api, errorMessage } from '../lib/api'
import type { GameCatalogItem } from '../lib/types'
import { Notice, PageHeader, StateBlock } from '../components/UI'

export function GamesPage() {
  const [tenant, setTenant] = useState('t1')
  const [games, setGames] = useState<GameCatalogItem[]>([])
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const load = useCallback(async () => {
    try {
      const page = await api.games({ tenant_id: tenant })
      setGames(page.items); setError('')
    } catch (cause) { setError(errorMessage(cause)) }
    finally { setLoading(false) }
  }, [tenant])
  useEffect(() => {
    let active = true
    void api.games({ tenant_id: tenant }).then((page) => {
      if (active) { setGames(page.items); setError('') }
    }).catch((cause: unknown) => {
      if (active) setError(errorMessage(cause))
    }).finally(() => {
      if (active) setLoading(false)
    })
    return () => { active = false }
  }, [tenant])

  function replace(updated: GameCatalogItem) {
    setGames((current) => current.map((game) => game.game_id === updated.game_id ? { ...game, ...updated } : game))
  }

  async function toggleDisplay(game: GameCatalogItem) {
    setBusy(true); setError(''); setNotice('')
    try {
      const updated = await api.setGameDisplay(game.game_id, { tenant_id: tenant, enabled: !game.display_enabled })
      replace({ ...updated, accepting_bets: updated.display_enabled ? updated.accepting_bets : false })
      setNotice(`${game.name} 已${game.display_enabled ? '隐藏' : '显示'}；隐藏时自动停止接单`)
    } catch (cause) { setError(errorMessage(cause)) }
    finally { setBusy(false) }
  }

  async function toggleAccepting(game: GameCatalogItem) {
    setBusy(true); setError(''); setNotice('')
    try {
      replace(await api.setGameAccepting(game.game_id, { tenant_id: tenant, accepting: !game.accepting_bets }))
      setNotice(`${game.name} 接单开关已更新`)
    } catch (cause) { setError(errorMessage(cause)) }
    finally { setBusy(false) }
  }

  return <>
    <PageHeader title="游戏开关" subtitle="统一目录、规则版本与素材映射 · 展示关闭自动停止接单 · 所有变更写入审计" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel">
      <form className="filter-bar" onSubmit={(event) => { event.preventDefault(); setLoading(true); setError(''); void load() }}>
        <label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label>
        <button className="button primary">查询</button>
      </form>
    </section>
    <section className="panel">
      <StateBlock loading={loading} error={error} empty={!games.length}>
        <div className="table-wrap"><table>
          <thead><tr><th>游戏</th><th>分类</th><th>规则版本</th><th>素材键</th><th>展示</th><th>接单</th><th>操作</th></tr></thead>
          <tbody>{games.map((game) => <tr key={game.game_id}>
            <td>{game.name}<small className="muted">{game.game_id}</small></td>
            <td>{game.category}</td><td>{game.rule_version}</td><td>{game.asset_key}</td>
            <td>{game.display_enabled ? '显示' : '隐藏'}</td><td>{game.accepting_bets ? '接单' : '停止'}</td>
            <td><div className="record-actions">
              <button className="button secondary small" disabled={busy} aria-label={`${game.display_enabled ? '隐藏' : '显示'}${game.name}`} onClick={() => void toggleDisplay(game)}>{game.display_enabled ? '隐藏' : '显示'}</button>
              <button className="button secondary small" disabled={busy || !game.display_enabled} aria-label={`${game.accepting_bets ? '停止' : '恢复'}${game.name}接单`} onClick={() => void toggleAccepting(game)}>{game.accepting_bets ? '停止接单' : '恢复接单'}</button>
            </div></td>
          </tr>)}</tbody>
        </table></div>
      </StateBlock>
    </section>
  </>
}
