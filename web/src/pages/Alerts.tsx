import { useState, type FormEvent } from 'react'
import { api, isDemo, query, type AlertEvent, type Rule } from '../api'
import { useApp } from '../App'
import { ago, duration, metricNames, useApi, useNow, when } from '../lib'
import { Confirm, Dialog, Empty, Field, Panel, Problem, Status } from '../ui'

export function Alerts() {
  const { admin, nodeName, servers } = useApp()
  const { data, error, reload } = useApi<{ events: AlertEvent[]; rules: Rule[] }>('/alerts', 10000)
  const now = useNow(10000)
  const [edit, setEdit] = useState<Rule | 'new' | null>(null)
  const [err, setErr] = useState('')
  if (!data) return <Problem>{error}</Problem>
  const say = (r: { metric: string; op: string; threshold: number }) => `${metricNames[r.metric]?.name} ${r.op === '<' ? 'below' : 'above'} ${r.threshold}${metricNames[r.metric]?.unit}`
  return (
    <>
      <Problem>{err || error}</Problem>
      <Panel title="What happened">
        {data.events.length === 0 ? <Empty title="No alerts so far" /> : (
          <div className="scroll"><table><thead><tr><th>State</th><th>Alert</th><th>Server</th><th className="r">Value</th><th>Started</th><th>Lasted</th><th></th></tr></thead>
            <tbody>{data.events.map((e) => <tr key={e.id}>
              <td>{e.closed ? <Status tone="mute">Over</Status> : <Status tone="bad">Open</Status>}</td>
              <td>{say(e)}</td><td>{nodeName(e.node_id)}</td><td className="r num">{e.value.toFixed(1)}{metricNames[e.metric]?.unit}</td>
              <td title={when(e.opened)}>{ago(e.opened, now)}</td><td className="num">{e.closed ? duration((e.closed - e.opened) / 1000) : 'ongoing'}</td>
              <td className="r">{metricNames[e.metric]?.calls && <a href={'#/calls' + query({ node: e.node_id, from: e.opened - 30 * 60000, to: e.closed || undefined, result: e.metric === 'mos' ? 'poor' : e.metric === 'acd' ? undefined : 'unanswered' })}>See the calls</a>}</td>
            </tr>)}</tbody></table></div>)}
      </Panel>
      {admin && <Panel title="Rules" note="Checked every 30 seconds" tools={!isDemo && <button type="button" className="primary" onClick={() => setEdit('new')}>Add a rule</button>}>
        {data.rules.length === 0 ? <Empty title="No rules yet">Add one to hear about a problem before your customers call.</Empty> : (
          <div className="scroll"><table><thead><tr><th>Alert when</th><th>Server</th><th>Over</th><th>Sends to</th><th></th></tr></thead>
            <tbody>{data.rules.map((r) => <tr key={r.id} className={r.enabled ? '' : 'off'}>
              <td>{say(r)}{!r.enabled && ' (off)'}</td><td>{r.node_id ? nodeName(r.node_id) : 'Every server'}</td>
              <td>{['active', 'capacity', 'silent'].includes(r.metric) ? 'right now' : `the last ${r.window_min} min`}{metricNames[r.metric]?.calls && r.min_calls > 0 && `, from ${r.min_calls} calls`}</td>
              <td>{r.webhook ? 'Webhook' : 'This page'}</td>
              <td className="r">{!isDemo && <><button type="button" className="ghost" onClick={() => setEdit(r)}>Edit</button><Confirm label="Remove" sure="Remove rule" onYes={() => api('/rules/' + r.id, 'DELETE').then(reload, (e) => setErr(e.message))} /></>}</td>
            </tr>)}</tbody></table></div>)}
      </Panel>}
      {edit && <Edit rule={edit === 'new' ? null : edit} servers={servers} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); reload() }} />}
    </>
  )
}

function Edit({ rule, servers, onClose, onSaved }: { rule: Rule | null; servers: { id: number; name: string }[]; onClose: () => void; onSaved: () => void }) {
  const [metric, setMetric] = useState(rule?.metric ?? 'asr')
  const [error, setError] = useState('')
  const save = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const f = Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>
    try {
      await api(rule ? '/rules/' + rule.id : '/rules', rule ? 'PUT' : 'POST', { node_id: f.node ? +f.node : null, metric, op: f.op, threshold: +f.threshold, window_min: +(f.window ?? 5) || 5, min_calls: +(f.min_calls ?? 0) || 0, enabled: !!f.enabled, webhook: f.webhook })
      onSaved()
    } catch (e) { setError((e as Error).message) }
  }
  const instant = ['active', 'capacity', 'silent'].includes(metric)
  return (
    <Dialog title={rule ? 'Edit rule' : 'Add a rule'} onClose={onClose}>
      <form onSubmit={save}>
        <Field label="Watch"><select value={metric} onChange={(e) => setMetric(e.target.value)}>{Object.entries(metricNames).map(([k, v]) => <option key={k} value={k}>{v.name}</option>)}</select></Field>
        <Field label="Alert when it is"><div className="pair"><select name="op" aria-label="Above or below" key={metric} defaultValue={rule?.op ?? (['asr', 'ner', 'acd', 'mos'].includes(metric) ? '<' : '>')}><option value="<">below</option><option value=">">above</option></select>
          <input name="threshold" aria-label={'Limit' + metricNames[metric].unit} type="number" step="any" required defaultValue={rule?.threshold} /></div></Field>
        <Field label="On"><select name="node" defaultValue={rule?.node_id ?? ''}><option value="">Every server</option>{servers.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</select></Field>
        {!instant && <Field label="Over the last minutes"><input name="window" type="number" min="1" max="1440" defaultValue={rule?.window_min ?? 15} /></Field>}
        {metricNames[metric].calls && <Field label="Only with at least this many calls" hint="Keeps a quiet night from raising alarms."><input name="min_calls" type="number" min="0" defaultValue={rule?.min_calls ?? 20} /></Field>}
        <Field label="Webhook address" hint="Optional. Works with Slack, Mattermost and anything that accepts JSON."><input name="webhook" type="url" defaultValue={rule?.webhook ?? ''} placeholder="https://" /></Field>
        <label className="check"><input type="checkbox" name="enabled" defaultChecked={rule?.enabled ?? true} />Rule is on</label>
        <Problem>{error}</Problem>
        <div className="actions"><button className="primary">Save</button></div>
      </form>
    </Dialog>
  )
}
