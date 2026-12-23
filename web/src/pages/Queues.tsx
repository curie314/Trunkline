import { query, type Queue } from '../api'
import { useApp } from '../App'
import { ago, duration, num, useApi } from '../lib'
import { Empty, Mark, Problem } from '../ui'
import type { Tone } from '../lib'

const states: [string, string, Tone][] = [['ringing', 'Ringing', 'live'], ['talking', 'In a call', 'live'], ['ready', 'Ready', 'good'], ['paused', 'Paused', 'warn'], ['offline', 'Offline', 'bad']]

export function Queues() {
  const { node, nodeName, servers } = useApp()
  const { data, error } = useApi<{ now: number; queues: Queue[] }>('/queues' + query({ node }), 5000)
  if (error && !data) return <Problem>{error}</Problem>
  if (!data) return null
  const broken = servers.filter((s) => s.queue_error && (!node || String(s.id) === node))
  const errors = broken.map((s) => <Problem key={s.id}>{s.name}: queues cannot be read, {s.queue_error}. Run sudo ./install.sh check on that server.</Problem>)
  if (!data.queues.length && broken.length) return <>{errors}</>
  if (!data.queues.length) return <Empty title="No queue data yet">Give the agent on your Asterisk server a read-only manager login (step 4 under Servers, Connection steps) and its queues show up here.</Empty>
  return (
    <>
      <Problem>{error}</Problem>{errors}
      <div className="queues">{data.queues.map((q) => {
        const n = (s: string) => q.members.filter((m) => m.state === s).length
        const total = q.completed + q.abandoned
        const stale = data.now - q.ts > 60000
        return (
          <section className="panel queue" key={q.node_id + q.name}>
            <header><div><h2>{q.name}</h2><p>{servers.length > 1 && nodeName(q.node_id) + ' · '}{stale ? <Mark tone="warn" /> : null}{stale ? 'Last update ' + ago(q.ts, data.now) : `${n('ready')} of ${q.members.length} agents ready`}</p></div></header>
            <div className="wait"><div><strong className="num">{q.waiting}</strong><span>waiting</span></div><div><strong className="num">{q.waiting ? duration(q.longest) : '–'}</strong><span>longest wait</span></div>
              <div><strong className="num">{total ? Math.round(q.sl) + '%' : '–'}</strong><span>within {q.sl_target} s</span></div></div>
            <dl><div><dt>Answered</dt><dd className="num">{num(q.completed)}</dd></div><div><dt>Abandoned</dt><dd className="num">{num(q.abandoned)}{total > 0 && <small> {((100 * q.abandoned) / total).toFixed(1)}%</small>}</dd></div><div><dt>Average wait</dt><dd className="num">{duration(q.hold)}</dd></div><div><dt>Average talk</dt><dd className="num">{duration(q.talk)}</dd></div></dl>
            <ul className="agents">{[...q.members].sort((a, b) => states.findIndex((s) => s[0] === a.state) - states.findIndex((s) => s[0] === b.state) || a.name.localeCompare(b.name)).map((m) => {
              const s = states.find((s) => s[0] === m.state) ?? states[4]
              return <li key={m.name} title={`${m.taken} calls taken`}><Mark tone={s[2]} /><span>{m.name}</span><small>{s[1]}</small></li>
            })}</ul>
          </section>)
      })}</div>
      <p className="dim">Totals are Asterisk's own and restart from zero when its queues are reloaded.</p>
    </>
  )
}
