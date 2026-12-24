import { useMemo, useState, type CSSProperties, type ReactNode } from 'react'
import { isDemo, type Message, type Quality, type Trace } from '../api'
import { duration, useApi, when } from '../lib'
import { Copy, Dir, Empty, Mark, Outcome, Panel, Problem } from '../ui'
import { TimeChart } from '../charts'

const hostOf = (a: string) => a.replace(/:\d+$/, '').replace(/^\[|\]$/g, '')

export function TracePage({ id }: { id: string }) {
  const { data: d, error, reload } = useApi<Trace>('/calls/' + id)
  const [both, setBoth] = useState(true)
  const c = d?.call
  const msgs = useMemo(() => (d ? (both ? d.messages : d.messages.filter((m) => m.call_id === d.call.call_id)) : []), [d, both])
  if (!d || !c) return error ? <><Problem>{error}</Problem><a href="#/calls">Back to call search</a></> : null
  const rel = d.related.length > 0
  const seen = d.seen ?? []
  const servers = Object.values(d.servers ?? {})
  return (
    <>
      <section className="panel callhead">
        <div className="parties num"><Dir dir={c.direction} /><span>{c.from_user || 'unknown'}</span><i aria-label="to">→</i><span>{c.to_user || 'unknown'}</span></div>
        <dl>
          <div><dt>Result</dt><dd><Outcome call={c} /></dd></div>
          <div><dt>Started</dt><dd className="num">{when(c.start)}</dd></div>
          <div><dt>Duration</dt><dd className="num">{c.answer && c.end ? duration((c.end - c.answer) / 1000) : '–'}</dd></div>
          <div><dt>Delay before ringing</dt><dd className="num">{c.ring ? ((c.ring - c.start) / 1000).toFixed(2) + ' s' : '–'}</dd></div>
          <div><dt>Ended by</dt><dd>{c.ended_by || '–'}</dd></div>
          <div><dt>Peer</dt><dd>{c.peer || c.peer_ip}</dd></div>
          <div><dt>Codec</dt><dd>{c.codec || '–'}</dd></div>
          <div><dt>Voice quality</dt><dd className="num">{c.reports ? `MOS ${c.mos.toFixed(2)}` : 'not reported'}</dd></div>
          <div><dt>{servers.length > 1 ? 'Servers' : 'Server'}</dt><dd>{servers.length > 1 ? servers.join(', ') : d.server}</dd></div>
          <div className="wide"><dt>Call-ID</dt><dd className="mono">{c.call_id}</dd></div>
        </dl>
        <div className="actions">
          {!isDemo && <a className="button primary" href={`/api/calls/${c.id}/pcap${rel && both ? '?related=1' : ''}`} download>Download pcap</a>}
          <button type="button" onClick={() => navigator.clipboard?.writeText(msgs.map((m) => `--- ${new Date(m.ts / 1000).toISOString()} ${m.src} > ${m.dst}\n${m.raw}`).join('\n')).catch(() => {})}>Copy trace as text</button>
          {c.state !== 'ended' && <button type="button" onClick={reload}>Refresh, the call is still up</button>}
          {rel && <label className="check"><input type="checkbox" checked={both} onChange={(e) => setBoth(e.target.checked)} />Show the other leg{d.related.length > 1 ? 's' : ''} too</label>}
        </div>
        {rel && !d.related_certain && <p className="dim">The other leg was matched by number and time, so check that it is the right one.</p>}
      </section>
      {d.findings.length > 0 && (
        <ul className="findings">{d.findings.map((f) => <li key={f.title} className={f.level}><Mark tone={f.level === 'critical' ? 'bad' : f.level === 'warning' ? 'warn' : 'mute'} /><div><strong>{f.title}</strong><p>{f.text}</p></div></li>)}</ul>
      )}
      {msgs.length === 0 ? <Empty title="The trace for this call is gone">SIP traces are kept for a shorter time than call records.</Empty> : <Ladder msgs={msgs} hosts={d.hosts} main={c.call_id} mixed={rel && both} />}
      {seen.length > 1 && <Panel title="This leg on each server" note="A proxy passes a call on under the same Call-ID. Together it counts as one leg.">
        <div className="scroll"><table><thead><tr><th></th><th>Server</th><th>Result</th><th>Peer</th><th className="r">Duration</th></tr></thead><tbody>{seen.map((r) => (
          <tr key={r.id}><td><Dir dir={r.direction} /></td><td>{d.servers?.[r.node_id]}</td><td><Outcome call={r} /></td><td>{r.peer || d.hosts[r.peer_ip] || r.peer_ip}</td><td className="r num">{r.answer && r.end ? duration((r.end - r.answer) / 1000) : '–'}</td></tr>))}</tbody></table></div>
      </Panel>}
      {rel && <Panel title="Other legs of this call">
        <div className="scroll"><table><tbody>{d.related.map((r) => (
          <tr key={r.id}><td><Dir dir={r.direction} /></td><td className="num"><a href={'#/call/' + r.id}>{r.from_user} → {r.to_user}</a></td><td><Outcome call={r} /></td><td>{r.peer || r.peer_ip}</td><td className="r num">{r.answer && r.end ? duration((r.end - r.answer) / 1000) : '–'}</td></tr>))}</tbody></table></div>
      </Panel>}
      {d.quality.length > 1 && <QualityCharts q={d.quality} />}
    </>
  )
}

export function Ladder({ msgs, hosts, main, mixed }: { msgs: Message[]; hosts: Record<string, string>; main?: string; mixed?: boolean }) {
  const [sel, setSel] = useState(0)
  const cols = useMemo(() => {
    // Keep a server that is on both legs in the middle.
    const seen: string[] = []
    const add = (h: string, near?: string) => { if (!seen.includes(h)) { const i = near ? seen.indexOf(near) : -1; if (i === 0 && seen.length > 1) seen.unshift(h); else seen.push(h) } }
    for (const m of msgs) { add(hostOf(m.src)); add(hostOf(m.dst), hostOf(m.src)) }
    return seen
  }, [msgs])
  const m = msgs[Math.min(sel, msgs.length - 1)]
  const many = useMemo(() => new Set(msgs.flatMap((x) => x.on ?? [])).size > 1, [msgs])
  const at = (h: string) => ((cols.indexOf(h) + 0.5) / cols.length) * 100
  return (
    <div className={'trace' + (cols.length > 5 ? ' stacked' : cols.length > 3 ? ' long' : '')} style={{ '--cols': cols.length } as CSSProperties}>
      <section className="panel ladder" aria-label="Message flow"><div>
        <div className="hosts" style={{ gridTemplateColumns: `64px repeat(${cols.length}, minmax(0,1fr))` }}><span />{cols.map((h) => <div key={h}><strong>{hosts[h] || h}</strong>{hosts[h] && <small className="num">{h}</small>}</div>)}</div>
        <ol>{msgs.map((x, i) => {
          const a = at(hostOf(x.src)), b = at(hostOf(x.dst)), same = a === b
          const dt = i ? Math.max(0, x.ts - msgs[i - 1].ts) / 1000 : 0
          const tone = x.code >= 400 && x.code !== 401 && x.code !== 407 && x.code !== 487 ? 'bad' : x.code >= 200 && x.code < 300 ? 'ok' : ''
          return (
            <li key={x.id}><button type="button" aria-pressed={i === sel} onClick={() => setSel(i)} className={(tone + (mixed && x.call_id !== main ? ' other' : '')).trim()}
              onKeyDown={(e) => { const k = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0; if (k) { e.preventDefault(); const n = Math.max(0, Math.min(msgs.length - 1, i + k)); setSel(n); (e.currentTarget.closest('ol')!.children[n].firstChild as HTMLElement).focus() } }}>
              <time className="num" title={new Date(x.ts / 1000).toISOString()}>{i === 0 ? '0' : dt < 1000 ? `+${dt.toFixed(0)} ms` : `+${(dt / 1000).toFixed(1)} s`}</time>
              <span className="lane">
                {cols.map((h) => <i key={h} className="rail" style={{ left: at(h) + '%' }} />)}
                <span className="lbl" style={same ? { left: a + '%', transform: 'translateX(-50%)' } : { left: Math.min(a, b) + '%', width: Math.abs(a - b) + '%' }}><span title={x.label}>{x.label}</span>{x.sdp && <em>SDP</em>}{x.repeat && <em className="rep">repeated</em>}</span>
                {!same && <span className={'arrow ' + (b > a ? 'right' : 'left')} style={{ left: Math.min(a, b) + '%', width: Math.abs(a - b) + '%' }} />}
              </span>
            </button></li>)
        })}</ol></div>
      </section>
      <section className="panel raw" aria-label="Selected message">
        <header><div><h2>{m.label}</h2><p className="num">{m.src} → {m.dst} · {transport(m)} · {when(m.ts / 1000)}.{String(Math.floor(m.ts / 1000) % 1000).padStart(3, '0')}{many && m.on && ` · recorded by ${m.on.join(' and ')}`}</p></div><Copy text={m.raw} /></header>
        <pre>{colour(m.raw)}</pre>
      </section>
    </div>
  )
}

const key = /^(from|to|call-id|cseq|contact|via|reason|x-cid|warning)$/i
function colour(raw: string): ReactNode[] {
  let body = false
  return raw.replace(/\r/g, '').split('\n').map((l, i) => {
    if (l === '') body = true
    const m = !body && i > 0 ? /^([\w-]+):(.*)$/.exec(l) : null
    return <span key={i} className={i === 0 ? 'first' : body ? 'body' : m && key.test(m[1]) ? 'key' : ''}>{m ? <><b>{m[1]}:</b>{m[2]}</> : l}{'\n'}</span>
  })
}

function QualityCharts({ q }: { q: Quality[] }) {
  const ts = q.map((x) => x.ts)
  const step = 1000
  return (
    <div className="two">
      <Panel title="Packet loss" note="From the call's own RTCP reports"><TimeChart label="Packet loss during the call" kind="line" height={150} ts={ts} step={step} max={Math.max(5, ...q.map((x) => Math.ceil(x.loss)))} format={(v) => v.toFixed(1) + '%'} series={[{ name: 'Loss', color: 'var(--in)', values: q.map((x) => x.loss) }]} /></Panel>
      <Panel title="Jitter" note="Variation in packet arrival"><TimeChart label="Jitter during the call" kind="line" height={150} ts={ts} step={step} max={Math.max(30, ...q.map((x) => Math.ceil(x.jitter)))} format={(v) => Math.round(v) + ' ms'} series={[{ name: 'Jitter', color: 'var(--in)', values: q.map((x) => x.jitter) }]} /></Panel>
    </div>
  )
}

/** TLS arrives already decrypted and marked as TCP; only the Via header still tells. */
function transport(m: { proto: number; raw: string }) {
  return m.raw.match(/^(?:Via|v)\s*:\s*SIP\/2\.0\/(\w+)/im)?.[1].toUpperCase() ?? (m.proto === 6 ? 'TCP' : 'UDP')
}
