import { useState } from 'react'
import { query, type Message, type Reg } from '../api'
import { useApp } from '../App'
import { ago, useApi } from '../lib'
import { Dialog, Empty, Problem, Seg, Status } from '../ui'
import { Ladder } from './Trace'

export function Phones() {
  const { node, nodeName, servers, traces } = useApp()
  const [q, setQ] = useState('')
  const [only, setOnly] = useState<'' | 'bad'>('')
  const [show, setShow] = useState<Reg | null>(null)
  const { data, error } = useApi<{ now: number; regs: Reg[] }>('/regs' + query({ node }), 10000)
  const state = (r: Reg) => r.code >= 300 ? 'refused' : r.expires === 0 ? 'off' : r.expires < data!.now ? 'expired' : 'ok'
  const all = data?.regs ?? []
  const bad = all.filter((r) => state(r) !== 'ok').length
  const t = q.trim().toLowerCase()
  const rows = all.filter((r) => (!only || state(r) !== 'ok') && (!t || (r.aor + r.src + r.user_agent).toLowerCase().includes(t)))
  return (
    <>
      <div className="filters">
        <input type="search" placeholder="Extension, address or model" aria-label="Filter phones" value={q} onChange={(e) => setQ(e.target.value)} />
        <Seg label="State" value={only} onChange={setOnly} options={[['', `All ${all.length}`], ['bad', `With a problem ${bad}`]]} />
      </div>
      <Problem>{error}</Problem>
      {data && rows.length === 0 ? <Empty title={all.length ? 'No phone matches' : 'No registrations seen yet'}>{!all.length && 'Phones show up here the next time they register, usually within an hour.'}</Empty> : data && (
        <div className="panel scroll"><table>
          <thead><tr><th>Phone</th><th>State</th><th>Address</th><th>Model</th><th>Last registered</th>{servers.length > 1 && <th>Server</th>}<th></th></tr></thead>
          <tbody>{rows.slice(0, 500).map((r) => { const s = state(r); return (
            <tr key={r.node_id + r.aor}>
              <td className="num"><strong>{r.aor.split('@')[0]}</strong></td>
              <td>{s === 'ok' ? <Status tone="good">Registered</Status> : s === 'refused' ? <Status tone="bad">Refused, {r.code} {r.reason}</Status> : s === 'off' ? <Status tone="mute">Signed off</Status> : <Status tone="warn">Expired</Status>}</td>
              <td className="num">{r.src}</td><td>{r.user_agent}</td><td>{ago(r.ts, data.now)}</td>{servers.length > 1 && <td>{nodeName(r.node_id)}</td>}
              <td className="r">{traces && <button type="button" className="ghost" onClick={() => setShow(r)}>Trace</button>}</td>
            </tr>) })}</tbody>
        </table></div>
      )}
      {show && <Dialog title={`Registration of ${show.aor.split('@')[0]}`} onClose={() => setShow(null)}><RegTrace r={show} /></Dialog>}
    </>
  )
}

function RegTrace({ r }: { r: Reg }) {
  const { data, error } = useApi<{ messages: Message[]; hosts: Record<string, string> }>('/regs/trace' + query({ node: r.node_id, call_id: r.call_id }))
  if (error) return <Problem>{error}</Problem>
  if (!data) return null
  return data.messages.length ? <Ladder msgs={data.messages} hosts={data.hosts} /> : <Empty title="The trace is past its retention time" />
}
