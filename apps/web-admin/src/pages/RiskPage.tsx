import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { api, errorMessage } from '../lib/api'
import type { RiskRule } from '../lib/types'
import { useTenant } from '../lib/useTenant'
import { Notice, PageHeader, StateBlock } from '../components/UI'

const emptyRule: Partial<RiskRule> & { tenant_id: string } = { tenant_id: 't1', rule_type: 'amount', scene: 'withdraw', subject_type: 'user', action: 2, score: 20, enabled: true }

export function RiskPage() {
  const { tenant, setTenant } = useTenant()
  const [rules, setRules] = useState<RiskRule[]>([])
  const [form, setForm] = useState(emptyRule)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState(false)
  const load = useCallback(async () => {
    setError('')
    try { setRules(await api.riskRules({ tenant_id: tenant })) } catch (cause) { setError(errorMessage(cause)) }
  }, [tenant])
  // oxlint-disable-next-line react/set-state-in-effect -- 首次加载由 effect 触发，加载态需要同步进入
  useEffect(() => { void load() }, [load])

  async function submit(event: FormEvent) {
    event.preventDefault(); setBusy(true); setError(''); setNotice('')
    try { await api.createRiskRule(form); setNotice('风控规则已创建'); setForm(emptyRule); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  async function toggle(rule: RiskRule) {
    setBusy(true); setError('')
    try { await api.updateRiskRule(rule.id, { enabled: !rule.enabled }, { tenant_id: rule.tenant_id }); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }
  async function remove(rule: RiskRule) {
    if (!window.confirm(`删除规则 #${rule.id}?`)) return
    setBusy(true); setError('')
    try { await api.deleteRiskRule(rule.id, { tenant_id: tenant }); await load() }
    catch (cause) { setError(errorMessage(cause)) } finally { setBusy(false) }
  }

  return <><PageHeader title="风控规则" subtitle="规则查询、创建、启停与软删除 · 所有操作写入审计" />
    {notice && <Notice>{notice}</Notice>}{error && <Notice tone="danger">{error}</Notice>}
    <section className="panel"><form className="filter-bar" onSubmit={(event) => { event.preventDefault(); void load() }}><label>租户 ID<input value={tenant} onChange={(event) => setTenant(event.target.value)} /></label><button className="button primary">查询</button></form></section>
    <section className="panel"><StateBlock loading={!rules.length && busy} error="" empty={!rules.length}><div className="table-wrap"><table><thead><tr><th>ID</th><th>类型</th><th>场景</th><th>动作</th><th>分值</th><th>启用</th><th>操作</th></tr></thead><tbody>{rules.map((rule) => <tr key={rule.id}><td>#{rule.id}</td><td>{rule.rule_type}</td><td>{rule.scene}</td><td>{rule.action}</td><td>{rule.score}</td><td>{rule.enabled ? '是' : '否'}</td><td><div className="record-actions"><button className="button secondary small" disabled={busy} onClick={() => void toggle(rule)}>{rule.enabled ? '停用' : '启用'}</button><button className="button danger-outline small" disabled={busy} onClick={() => void remove(rule)}>删除</button></div></td></tr>)}</tbody></table></div></StateBlock></section>
    <section className="panel"><h2>新建规则</h2><form className="form-grid" onSubmit={(event) => void submit(event)}><label>类型<input value={form.rule_type} onChange={(event) => setForm({ ...form, rule_type: event.target.value })} required /></label><label>场景<select value={form.scene} onChange={(event) => setForm({ ...form, scene: event.target.value })}><option>withdraw</option><option>deposit</option><option>bet</option></select></label><label>主体<select value={form.subject_type} onChange={(event) => setForm({ ...form, subject_type: event.target.value })}><option>user</option><option>ip</option><option>device</option></select></label><label>动作<input type="number" min={1} max={3} value={form.action} onChange={(event) => setForm({ ...form, action: Number(event.target.value) })} /></label><label>分值<input type="number" value={form.score} onChange={(event) => setForm({ ...form, score: Number(event.target.value) })} /></label><label>金额阈值<input type="number" value={form.threshold_minor ?? ''} onChange={(event) => setForm({ ...form, threshold_minor: event.target.value ? Number(event.target.value) : undefined })} /></label><label>窗口秒<input type="number" value={form.window_seconds ?? ''} onChange={(event) => setForm({ ...form, window_seconds: event.target.value ? Number(event.target.value) : undefined })} /></label><label>匹配值<input value={form.match_value ?? ''} onChange={(event) => setForm({ ...form, match_value: event.target.value })} /></label><button className="button primary" disabled={busy}>创建规则</button></form></section></>
}
