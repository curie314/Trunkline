import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api, isDemo, query, type Call, type CallRow, type Kpi } from '../api'
import { useApp } from '../App'
import { duration, go, num, outcome, pct, useApi, when } from '../lib'
import { Confirm, Dir, Empty, Field, Outcome, Problem, Seg } from '../ui'

interface Page { calls: CallRow[]; next: string; summary: Kpi; week: boolean }
const local = (ms: string | null) => {
  if (!ms) return ''
  const d = new Date(+ms)
  return new Date(+ms - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}
const results: [string, string][] = [['', 'Any result'], ['answered', 'Answered'], ['unanswered', 'Not answered'], ['failed', 'Failed'], ['rejected', 'Rejected'], ['noanswer', 'No answer'], ['busy', 'Busy'],
  ['canceled', 'Caller gave up'], ['timeout', 'No reply'], ['lost', 'No hang-up seen'], ['poor', 'Poor audio (MOS under 3.6)'], ['active', 'Still active']]
const more = ['caller', 'callee', 'min', 'max', 'code']
const times: [string, string][] = [['1h', 'Last hour'], ['today', 'Today'], ['yesterday', 'Yesterday'], ['', '7 days'], ['dates', 'Choose dates']]
// Links from other pages name what they look for. All of it fits the one box.
const boxed = ['q', 'number', 'ip', 'call_id']

/** The time button in the address, as the server wants it. */
function span(time: string | null): Record<string, string> {
  if (time === '1h') return { last: '60' }
  const d = new Date()
  const midnight = (back: number) => String(new Date(d.getFullYear(), d.getMonth(), d.getDate() - back).getTime())
  if (time === 'today') return { from: midnight(0) }
  if (time === 'yesterday') return { from: midnight(1), to: midnight(0) }
  return {}
}

export function Calls({ params }: { params: URLSearchParams }) {
  const { node, setNode, nodes, servers, reloadNodes, traces } = useApp()
  // A link from another page can name a server.
  const linked = params.get('node')
  useEffect(() => { if (linked !== null) { setNode(linked); const p = new URLSearchParams(params); p.delete('node'); history.replaceState(null, '', '#/calls?' + p); dispatchEvent(new HashChangeEvent('hashchange')) } }, [linked])
  const q = new URLSearchParams(params)
  const time = params.get('from') || params.get('to') ? 'dates' : params.get('time') ?? ''
  q.delete('time')
  for (const [k, v] of Object.entries(span(time))) q.set(k, v)
  if (node) q.set('node', node)
  const qs = q.size ? '?' + q : ''
  const { data, error, loading } = useApi<Page>(linked === null ? '/calls' + qs : null)
  const [extra, setExtra] = useState<{ for: string; calls: CallRow[]; next: string }>({ for: '', calls: [], next: '' })
  const [err, setErr] = useState('')
  const file = useRef<HTMLInputElement>(null)
  const [reading, setReading] = useState(false)
  const picked = nodes.find((n) => String(n.id) === node)
  const add = extra.for === qs ? extra : { calls: [], next: data?.next ?? '' }
  const rows = [...(data?.calls ?? []), ...add.calls]

  const form = useRef<HTMLFormElement>(null)
  const [dates, setDates] = useState(false)
  const search = (pick = time) => {
    const f = Object.fromEntries(new FormData(form.current!)) as Record<string, string>
    for (const k of ['from', 'to']) if (f[k]) f[k] = String(new Date(f[k]).getTime())
    if (pick === 'dates') delete f.time
    else Object.assign(f, { time: pick, from: '', to: '' })
    go('calls' + query(f))
  }
  const submit = (e: FormEvent) => { e.preventDefault(); search(dates ? 'dates' : time) }
  const pickTime = (v: string) => { setDates(v === 'dates'); if (v !== 'dates') search(v) }
  const isFile = picked?.kind === 'import'
  const byDate = isFile || dates || time === 'dates'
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
      <form className="panel search" onSubmit={submit} ref={form} key={params.toString()}>
        <Field label="Search"><input name="q" type="search" defaultValue={boxed.map((k) => params.get(k)).find(Boolean) ?? ''} placeholder={traces ? 'Number, IP address or Call-ID' : 'IP address or Call-ID'} /></Field>
        <Field label="Result"><select name="result" defaultValue={params.get('result') ?? ''} onChange={() => search(dates ? 'dates' : time)}>{results.map(([v, t]) => <option key={v} value={v}>{t}</option>)}</select></Field>
        <Field label="Direction"><select name="dir" defaultValue={params.get('dir') ?? ''} onChange={() => search(dates ? 'dates' : time)}><option value="">Both ways</option><option value="in">Inbound</option><option value="out">Outbound</option></select></Field>
        <div className="times actions">
          {!isFile && <Seg label="Time" value={byDate ? 'dates' : time} onChange={pickTime} options={times} />}
          {byDate && <><Field label="From"><input name="from" type="datetime-local" defaultValue={local(params.get('from'))} /></Field>
          <Field label="Until"><input name="to" type="datetime-local" defaultValue={local(params.get('to'))} /></Field></>}
          <button className="primary">Search</button>
          {params.size > 0 && <a href="#/calls" onClick={() => setDates(false)}>Clear</a>}
          <span className="push" />
          {!isDemo && traces && <>
            <a className="button" href={'/api/calls.csv' + qs} download>Download CSV</a>
            <button type="button" disabled={reading} onClick={() => file.current?.click()}>{reading ? 'Reading the file' : 'Open a pcap file'}</button>
            <input ref={file} type="file" hidden accept=".pcap,.pcapng,.cap" onChange={(e) => { const f = e.target.files?.[0]; if (f) upload(f); e.target.value = '' }} />
          </>}
        </div>
        <details open={more.some((k) => params.get(k))}>
          <summary>More filters</summary>
          <div>
            {traces && <><Field label="Caller only"><input name="caller" defaultValue={params.get('caller') ?? ''} /></Field>
            <Field label="Callee only"><input name="callee" defaultValue={params.get('callee') ?? ''} /></Field></>}
            <Field label="SIP code"><input name="code" defaultValue={params.get('code') ?? ''} inputMode="numeric" pattern="[1-6][0-9][0-9]" title="A code from 100 to 699" /></Field>
            <Field label="Shortest, seconds"><input name="min" defaultValue={params.get('min') ?? ''} inputMode="decimal" /></Field>
            <Field label="Longest, seconds"><input name="max" defaultValue={params.get('max') ?? ''} inputMode="decimal" /></Field>
          </div>
        </details>
      </form>
      <Problem>{err || error}</Problem>
      {!traces && <p className="note">Your account shows figures only: the ends of phone numbers are hidden and traces are closed.</p>}
      {isFile && picked && (
        <p className="note">You are looking at the capture file <strong>{picked.name}</strong>. Its calls stay out of all live figures. <Confirm label="Remove this file" sure="Remove it and its calls" onYes={() => api('/imports/' + picked.id, 'DELETE').then(() => { setNode(''); reloadNodes() }, (e) => setErr(e.message))} /></p>
      )}
      {data && <p className={'summary' + (loading ? ' busy' : '')}><strong className="num">{num(data.summary.attempts)}</strong> call legs, one row per call · ASR {pct(data.summary.asr)} · ACD {data.summary.acd === null ? 'n/a' : duration(data.summary.acd)} · {num(Math.round(data.summary.minutes))} minutes{!isDemo && data.week && ' · last 7 days, choose dates to look further back'}</p>}
      {data && rows.length === 0 ? <Empty title="No calls match">Widen the time range or remove a filter.</Empty> : data && (
        <div className="panel scroll"><table className="calls">
          <thead><tr><th></th><th>Started</th><th>From</th><th>To</th><th>Result</th><th className="r">Duration</th><th className="r">PDD</th><th className="r">MOS</th><th>Peers</th>{servers.length > 1 && !node && <th>Server</th>}</tr></thead>
          <tbody>{rows.map((c) => <Row key={c.id} c={c} server={servers.length > 1 && !node} />)}</tbody>
        </table></div>
      )}
      {add.next && <button type="button" onClick={loadMore}>Show more calls</button>}
    </>
  )
}

const talk = (c: Call) => (c.answer && c.end ? duration((c.end - c.answer) / 1000) : '–')
const pdd = (c: Call) => (c.ring ? ((c.ring - c.start) / 1000).toFixed(1) + ' s' : '–')

/** One call. With more than one leg it opens to show each of them. */
function Row({ c, server }: { c: CallRow; server: boolean }) {
  const { nodeName, traces } = useApp()
  const [open, setOpen] = useState(false)
  const legs = c.legs ?? []
  const heard = (legs.length ? legs : [c]).filter((l) => l.reports)
  const places = [...new Set((legs.length ? legs : [c]).flatMap((l) => [l.node_id, ...(l.also ?? [])]))]
  const peers = [...new Set((legs.length ? legs : [c]).map((l) => l.peer || l.peer_ip))]
  // The first leg gives the result. When another one is what was searched for, or went wrong, that is said too.
  const own = outcome(c).text
  const other = legs.slice(1).filter((l) => outcome(l).text !== own || l.code !== c.code)
  const note = (legs[0]?.match === false && other.find((l) => l.match)) || (outcome(c).tone !== 'bad' && other.find((l) => outcome(l).tone === 'bad'))
  return (
    <>
      <tr className={traces ? 'link' : undefined} onClick={() => traces && go('call/' + c.id)}>
        <td>{legs.length ? <button type="button" className="open" aria-expanded={open} aria-label={`Show the ${legs.length} legs`} title={`${legs.length} legs`} onClick={(e) => { e.stopPropagation(); setOpen(!open) }}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 3l5 5-5 5" fill="none" stroke="currentColor" strokeWidth="2" /></svg></button> : <Dir dir={c.direction} />}</td>
        <td className="num">{when(c.start)}</td>
        <td className="num">{traces ? <a href={'#/call/' + c.id} onClick={(e) => e.stopPropagation()}>{c.from_user || 'unknown'}</a> : c.from_user || 'unknown'}</td>
        <td className="num">{c.to_user}</td>
        <td><Outcome call={c} />{note && <small>to {note.to_user || 'the other side'}: {outcome(note).text}{note.code >= 300 && outcome(note).tone !== 'mute' && ' ' + note.code}</small>}</td>
        <td className="r num">{talk(c)}</td>
        <td className="r num">{pdd(c)}</td>
        <td className="r num" title={heard.length > 1 ? 'The lowest of its legs' : undefined}>{heard.length ? Math.min(...heard.map((l) => l.mos)).toFixed(2) : '–'}</td>
        <td className="peers" title={peers.join(', ')}>{peers[0]}{peers.length > 1 && <><i aria-label="to"> → </i>{peers.length > 2 ? `${peers.length - 1} others` : peers[1]}</>}</td>
        {server && <td title={places.map(nodeName).join(', ')}>{nodeName(places[0])}{places.length > 1 && <span className="dim"> and {places.length - 1} more</span>}</td>}
      </tr>
      {open && legs.map((l) => (
        <tr key={l.id} className={'leg' + (l.match ? '' : ' off') + (traces ? ' link' : '')} onClick={() => traces && go('call/' + l.id)}>
          <td><Dir dir={l.direction} /></td>
          <td className="num">{when(l.start)}</td>
          <td className="num">{l.from_user || 'unknown'}</td>
          <td className="num">{l.to_user}</td>
          <td><Outcome call={l} /></td>
          <td className="r num">{talk(l)}</td>
          <td className="r num">{pdd(l)}</td>
          <td className="r num">{l.reports ? l.mos.toFixed(2) : '–'}</td>
          <td>{l.peer || <span className="num">{l.peer_ip}</span>}</td>
          {server && <td>{[l.node_id, ...(l.also ?? [])].map(nodeName).join(', ')}</td>}
        </tr>))}
      {open && !c.certain && <tr className="leg"><td /><td colSpan={server ? 9 : 8} className="dim">These legs were matched by number and time, so check that they belong together.</td></tr>}
    </>
  )
}
