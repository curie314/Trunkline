import { useState } from 'react'
import { query, type Live } from '../api'
import { useApp } from '../App'
import { duration, go, num, useApi, useNow } from '../lib'
import { Dir, Empty, Outcome, Problem, Seg } from '../ui'

export function LiveCalls() {
  const { node, nodeName, servers, traces } = useApp()
  const { data, error } = useApi<Live>('/live' + query({ node }), 2000)
  const [q, setQ] = useState('')
  const [state, setState] = useState<'' | 'answered' | 'ringing'>('')
  const local = useNow()
  // Durations run on the server's clock, which may differ from the viewer's.
  const [skew, setSkew] = useState({ for: 0, by: 0 })
  if (data && skew.for !== data.now) setSkew({ for: data.now, by: skew.for ? Math.min(skew.by, Date.now() - data.now) : Date.now() - data.now })
  const now = local - skew.by
  const t = q.trim().toLowerCase()
  const rows = (data?.calls ?? []).filter((c) =>
    (!state || (state === 'answered' ? c.state === 'answered' : c.state !== 'answered')) &&
    (!t || [c.from_user, c.to_user, c.peer_ip, c.peer, c.call_id].some((v) => v.toLowerCase().includes(t))))
  return (
    <>
      <div className="filters">
        <input type="search" placeholder="Number, carrier or address" aria-label="Filter live calls" value={q} onChange={(e) => setQ(e.target.value)} />
        <Seg label="State" value={state} onChange={setState} options={[['', `All ${data ? num(data.total) : ''}`], ['answered', `In call ${data ? num(data.answered) : ''}`], ['ringing', `Not answered yet ${data ? num(data.ringing + data.setup) : ''}`]]} />
      </div>
      <Problem>{error}</Problem>
      {data && rows.length === 0 ? <Empty title={data.total ? 'No live call matches' : 'No calls right now'}>{data.total ? 'Change the filter to see the others.' : 'New calls show up here within two seconds.'}</Empty> : (
        <div className="panel scroll"><table>
          <thead><tr><th></th><th>From</th><th>To</th><th>State</th><th className="r">Duration</th><th>Peer</th><th>Codec</th><th className="r">MOS</th>{servers.length > 1 && <th>Server</th>}</tr></thead>
          <tbody>{rows.slice(0, 300).map((c) => (
            <tr key={c.node_id + c.call_id} className={traces ? 'link' : undefined} onClick={() => traces && c.id && go('call/' + c.id)}>
              <td><Dir dir={c.direction} /></td>
              <td className="num">{c.id && traces ? <a href={'#/call/' + c.id}>{c.from_user || 'unknown'}</a> : c.from_user || 'unknown'}</td>
              <td className="num">{c.to_user}</td>
              <td><Outcome call={c} /></td>
              <td className="r num">{duration((now - (c.answer || c.start)) / 1000)}</td>
              <td>{c.peer || <span className="num">{c.peer_ip}</span>}</td>
              <td>{c.codec}</td>
              <td className="r num">{c.reports ? c.mos.toFixed(2) : '–'}</td>
              {servers.length > 1 && <td>{[c.node_id, ...(c.also ?? [])].map(nodeName).join(', ')}</td>}
            </tr>))}</tbody>
        </table></div>
      )}
      {rows.length > 300 && <p className="dim">Showing the 300 newest of {num(rows.length)}. Use the filter to narrow the list.</p>}
    </>
  )
}
