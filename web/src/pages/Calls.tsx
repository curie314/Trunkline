import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api, isDemo, query, type Call, type Kpi } from '../api'
import { useApp } from '../App'
import { duration, go, num, pct, useApi, when } from '../lib'
import { Confirm, Dir, Empty, Field, Outcome, Problem } from '../ui'

interface Page { calls: Call[]; next: string; summary: Kpi }
const local = (ms: string | null) => {
  if (!ms) return ''
  const d = new Date(+ms)
  return new Date(+ms - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}
const results: [string, string][] = [['', 'Any result'], ['answered', 'Answered'], ['unanswered', 'Not answered'], ['failed', 'Failed'], ['rejected', 'Rejected'], ['noanswer', 'No answer'], ['busy', 'Busy'],
  ['canceled', 'Caller gave up'], ['timeout', 'No reply'], ['lost', 'No hang-up seen'], ['poor', 'Poor audio (MOS under 3.6)'], ['active', 'Still active']]
const more = ['caller', 'callee', 'call_id', 'min', 'max', 'code']

export function Calls({ params }: { params: URLSearchParams }) {
  const { node, setNode, nodeName, nodes, servers, reloadNodes, traces } = useApp()
  // A link from another page can name a server.
  const linked = params.get('node')
  useEffect(() => { if (linked !== null) { setNode(linked); const p = new URLSearchParams(params); p.delete('node'); history.replaceState(null, '', '#/calls?' + p); dispatchEvent(new HashChangeEvent('hashchange')) } }, [linked])
  const q = new URLSearchParams(params)
  if (node) q.set('node', node)
  const qs = q.size ? '?' + q : ''
  const { data, error, loading } = useApi<Page>(linked === null ? '/calls' + qs : null)
  const [extra, setExtra] = useState<{ for: string; calls: Call[]; next: string }>({ for: '', calls: [], next: '' })
  const [err, setErr] = useState('')
  const file = useRef<HTMLInputElement>(null)
  const [reading, setReading] = useState(false)
  const picked = nodes.find((n) => String(n.id) === node)
  const add = extra.for === qs ? extra : { calls: [], next: data?.next ?? '' }
  const rows = [...(data?.calls ?? []), ...add.calls]

  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const f = Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>
    for (const k of ['from', 'to']) if (f[k]) f[k] = String(new Date(f[k]).getTime())
    go('calls' + query(f))
  }
  const loadMore = async () => {
    const p = new URLSearchParams(q)
    p.set('after', add.next)
    try {
      const d = await api<Page>('/calls?' + p)
      setExtra({ for: qs, calls: [...add.calls, ...d.calls], next: d.next })
    } catch (e) { setErr((e as Error).message) }
  }
  const upload = async (f: File) => {
    setReading(true)
    setErr('')
    const b = new FormData()
    b.append('file', f)
    try {
      const r = await api<{ node_id: number }>('/import', 'POST', b)
      reloadNodes()
      setNode(String(r.node_id))
      go('calls')
    } catch (e) { setErr((e as Error).message) }
    setReading(false)
  }
  return (
    <>
      <form className="panel search" onSubmit={submit} key={params.toString()}>
        {traces && <Field label="Number"><input name="number" defaultValue={params.get('number') ?? ''} placeholder="Caller or callee, any part" inputMode="tel" /></Field>}
        <Field label="Address"><input name="ip" defaultValue={params.get('ip') ?? ''} placeholder="IP, any part" /></Field>
        <Field label="Result"><select name="result" defaultValue={params.get('result') ?? ''}>{results.map(([v, t]) => <option key={v} value={v}>{t}</option>)}</select></Field>
        <Field label="Direction"><select name="dir" defaultValue={params.get('dir') ?? ''}><option value="">Both ways</option><option value="in">Inbound</option><option value="out">Outbound</option></select></Field>
        <Field label="From"><input name="from" type="datetime-local" defaultValue={local(params.get('from'))} /></Field>
        <Field label="Until"><input name="to" type="datetime-local" defaultValue={local(params.get('to'))} /></Field>
        <details open={more.some((k) => params.get(k))}>
          <summary>More filters</summary>
          <div>
            {traces && <><Field label="Caller only"><input name="caller" defaultValue={params.get('caller') ?? ''} /></Field>
            <Field label="Callee only"><input name="callee" defaultValue={params.get('callee') ?? ''} /></Field></>}
            <Field label="SIP code"><input name="code" defaultValue={params.get('code') ?? ''} inputMode="numeric" pattern="[1-6][0-9][0-9]" title="A code from 100 to 699" /></Field>
            <Field label="Shortest, seconds"><input name="min" defaultValue={params.get('min') ?? ''} inputMode="decimal" /></Field>
            <Field label="Longest, seconds"><input name="max" defaultValue={params.get('max') ?? ''} inputMode="decimal" /></Field>
            <Field label="Call-ID"><input name="call_id" defaultValue={params.get('call_id') ?? ''} /></Field>
          </div>
        </details>
        <div className="actions">
          <button className="primary">Search</button>
          {params.size > 0 && <a href="#/calls">Clear</a>}
          <span className="push" />
          {!isDemo && traces && <>
            <a className="button" href={'/api/calls.csv' + qs} download>Download CSV</a>
            <button type="button" disabled={reading} onClick={() => file.current?.click()}>{reading ? 'Reading the file' : 'Open a pcap file'}</button>
            <input ref={file} type="file" hidden accept=".pcap,.pcapng,.cap" onChange={(e) => { const f = e.target.files?.[0]; if (f) upload(f); e.target.value = '' }} />
          </>}
        </div>
      </form>
      <Problem>{err || error}</Problem>
      {!traces && <p className="note">Your account shows figures only: the ends of phone numbers are hidden and traces are closed.</p>}
      {picked?.kind === 'import' && (
        <p className="note">You are looking at the capture file <strong>{picked.name}</strong>. Its calls stay out of all live figures. <Confirm label="Remove this file" sure="Remove it and its calls" onYes={() => api('/imports/' + picked.id, 'DELETE').then(() => { setNode(''); reloadNodes() }, (e) => setErr(e.message))} /></p>
      )}
      {data && <p className={'summary' + (loading ? ' busy' : '')}><strong className="num">{num(data.summary.attempts)}</strong> call legs · ASR {pct(data.summary.asr)} · ACD {data.summary.acd === null ? 'n/a' : duration(data.summary.acd)} · {num(Math.round(data.summary.minutes))} minutes{!isDemo && !params.get('from') && !params.get('call_id') && picked?.kind !== 'import' && ' · last 7 days, set From to look further back'}</p>}
      {data && rows.length === 0 ? <Empty title="No calls match">Widen the time range or remove a filter.</Empty> : data && (
        <div className="panel scroll"><table>
          <thead><tr><th></th><th>Started</th><th>From</th><th>To</th><th>Result</th><th className="r">Duration</th><th className="r">PDD</th><th className="r">MOS</th><th>Peer</th>{servers.length > 1 && !node && <th>Server</th>}</tr></thead>
          <tbody>{rows.map((c) => (
            <tr key={c.id} className={traces ? 'link' : undefined} onClick={() => traces && go('call/' + c.id)}>
              <td><Dir dir={c.direction} /></td>
              <td className="num">{when(c.start)}</td>
              <td className="num">{traces ? <a href={'#/call/' + c.id}>{c.from_user || 'unknown'}</a> : c.from_user || 'unknown'}</td>
              <td className="num">{c.to_user}</td>
              <td><Outcome call={c} /></td>
              <td className="r num">{c.answer && c.end ? duration((c.end - c.answer) / 1000) : '–'}</td>
              <td className="r num">{c.ring ? ((c.ring - c.start) / 1000).toFixed(1) + ' s' : '–'}</td>
              <td className="r num">{c.reports ? c.mos.toFixed(2) : '–'}</td>
              <td>{c.peer || <span className="num">{c.peer_ip}</span>}</td>
              {servers.length > 1 && !node && <td>{[c.node_id, ...(c.also ?? [])].map(nodeName).join(', ')}</td>}
            </tr>))}</tbody>
        </table></div>
      )}
      {add.next && <button type="button" onClick={loadMore}>Show more calls</button>}
    </>
  )
}
