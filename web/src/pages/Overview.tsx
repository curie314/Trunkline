import { useState } from 'react'
import { isDemo, query, type AlertEvent, type Kpi, type Live, type Overview as Data, type Problems, type Trouble } from '../api'
import { useApp } from '../App'
import { Spark, TimeChart } from '../charts'
import { ago, duration, go, metricNames, num, pct, useApi, useNow } from '../lib'
import { Empty, Mark, Panel, Problem, Seg } from '../ui'

const ranges: [string, string][] = [['60', '1 hour'], ['360', '6 hours'], ['1440', '24 hours'], ['10080', '7 days'], ['43200', '30 days']]

export function Overview() {
  const { node, nodeName, servers } = useApp()
  const [range, setRange] = useState('360')
  const [dir, setDir] = useState<'' | 'in' | 'out'>('')
  const { data, error } = useApi<Data>('/overview' + query({ node, dir, range }), 15000)
  const { data: live, error: liveError } = useApi<Live>('/live' + query({ node }), 2000)
  const { data: alerts } = useApi<{ events: AlertEvent[] }>('/alerts', 15000)
  const { data: trouble } = useApi<Problems>('/problems' + query({ node }), 15000)
  const now = useNow(10000)
  const open = (alerts?.events ?? []).filter((e) => !e.closed && (!node || String(e.node_id) === node))
  const cap = servers.filter((s) => !node || String(s.id) === node)
  const away = cap.filter((s) => s.status === 'offline' && !open.some((e) => e.metric === 'silent' && e.node_id === s.id))
  const max = cap.length > 0 && cap.every((s) => s.max_calls > 0) ? cap.reduce((a, s) => a + s.max_calls, 0) : 0
  const search = (p: Record<string, string | number | undefined>) => go('calls' + query({ dir, ...p }))
  const s = data?.series ?? [] // the last bucket is still filling, so its ASR is left out
  const ts = s.map((p) => p.ts)
  const shown = (v: number | undefined) => (v === undefined ? '…' : num(v))
  const n = dir === 'in' ? live?.in : dir === 'out' ? live?.out : live?.total

  return (
    <>
      <Problem>{error ?? liveError}</Problem>
      <section className="attention" aria-label="What needs attention">
        {away.map((s) => (
          <button key={'s' + s.id} type="button" onClick={() => go('servers')}>
            <Mark tone="bad" /><span><strong>{s.name} sends no data.</strong> The last came {ago(Math.max(s.last_sip, s.last_agent), now)}, so its calls are missing here.</span><em>See the servers</em>
          </button>))}
        {trouble?.problems.map((p) => (
          <button key={p.kind + p.node_id + p.ip + p.result + p.code} type="button" onClick={() => go('calls' + query({ node: p.node_id, q: p.ip, dir: p.dir, result: p.result, code: p.code || undefined, time: '1h' }))}>
            <Mark tone={p.kind === 'audio' ? 'warn' : 'bad'} /><span><Trouble p={p} server={servers.length > 1 ? nodeName(p.node_id) : ''} name={nodeName(p.node_id)} /></span><em>See the calls</em>
          </button>))}
        {open.map((e) => (
          <button key={e.id} type="button" onClick={() => go('calls' + query({ node: e.node_id, result: metricNames[e.metric]?.calls ? 'unanswered' : undefined, from: e.opened - 30 * 60000 }))}>
            <Mark tone="bad" /><span><strong>{nodeName(e.node_id)}: {metricNames[e.metric]?.name} {e.op === '<' ? 'fell to' : 'rose to'} {e.value.toFixed(1)}{metricNames[e.metric]?.unit}.</strong> The limit is {e.threshold}{metricNames[e.metric]?.unit}. Started {ago(e.opened, now)}.</span><em>See the calls</em>
          </button>))}
        {trouble && !trouble.problems.length && !open.length && !away.length && trouble.legs > 0 &&
          <p><Mark tone="good" />No carrier or server stands out in the last hour.</p>}
      </section>
      <div className="filters">
        <Seg label="Period" value={range} onChange={setRange} options={isDemo ? ranges.slice(0, 3) : ranges} />
        <Seg label="Direction" value={dir} onChange={setDir} options={[['', 'Both ways'], ['in', 'Inbound'], ['out', 'Outbound']]} />
      </div>
      <section className="panel now">
        <div className="big">
          <h2>Active call legs</h2>
          <strong className="num">{shown(n)}</strong>
          <dl>
            {dir !== 'out' && <div><dt><i style={{ background: 'var(--in)' }} />Inbound</dt><dd className="num">{shown(live?.in)}</dd></div>}
            {dir !== 'in' && <div><dt><i style={{ background: 'var(--out)' }} />Outbound</dt><dd className="num">{shown(live?.out)}</dd></div>}
            {!!live?.other && !dir && <div><dt>Direction unknown</dt><dd className="num">{live.other}</dd></div>}
            {max > 0 && !dir && <div><dt>Of capacity</dt><dd className="num">{live ? Math.round((100 * live.total) / max) + '%' : '…'}</dd></div>}
          </dl>
          <p>A caller connected to an agent is two legs: one from the carrier, one to the phone.</p>
        </div>
        <TimeChart label="Peak active call legs over time" kind="area" height={300} ts={ts} step={data?.step ?? 60000} format={(v) => num(Math.round(v))}
          series={[
            ...(dir !== 'out' ? [{ name: 'Inbound', color: 'var(--in)', values: s.map((p) => (p.in === null ? null : p.in + (p.other ?? 0))) }] : []),
            ...(dir !== 'in' ? [{ name: 'Outbound', color: 'var(--out)', values: s.map((p) => p.out) }] : []),
          ]} />
      </section>
      {data && <Kpis d={data} />}
      <div className="two">
        <Panel title="Answer-seizure ratio (ASR)" note="Share of call attempts that were answered">
          <TimeChart label="ASR over time" kind="line" height={210} ts={ts} step={data?.step ?? 60000} min={0} max={100} format={(v) => Math.round(v) + '%'}
            series={[{ name: 'ASR', color: 'var(--in)', values: s.map((p, i) => (i === s.length - 1 ? null : p.asr)) }]} pickLabel="Click for the unanswered calls"
            onPick={(from, to) => search({ node, from, to, result: 'unanswered' })} />
        </Panel>
        <Panel title="Call attempts" note="By outcome">
          <TimeChart label="Call attempts over time" kind="bar" height={210} ts={ts} step={data?.step ?? 60000} format={(v) => num(Math.round(v))}
            series={[{ name: 'Answered', color: 'var(--in)', values: s.map((p) => p.answered) }, { name: 'Not answered', color: 'var(--quiet)', values: s.map((p) => p.attempts - p.answered) }]}
            pickLabel="Click for these calls" onPick={(from, to) => search({ node, from, to })} />
        </Panel>
      </div>
      {data && (
        <div className="two wide-left">
          <Panel title="Carriers and busiest peers" note="Name the addresses under Servers to recognise them here">
            {data.peers.length === 0 ? <Empty title="No calls in this period" /> : (
              <div className="scroll"><table>
                <thead><tr><th>Peer</th><th className="r">Attempts</th><th>ASR</th><th className="r">ACD</th><th className="r">PDD</th><th className="r">MOS</th></tr></thead>
                <tbody>{data.peers.map((p) => (
                  <tr key={p.node_id + p.ip} className="link" onClick={() => search({ node: p.node_id, ip: p.ip, from: data.now - +range * 60000 })}>
                    <td><a href={'#/calls' + query({ node: p.node_id, ip: p.ip, dir, from: data.now - +range * 60000 })} onClick={(e) => e.stopPropagation()}>{p.name || p.ip}</a>
                      <small>{[p.name && p.ip, !node && servers.length > 1 && nodeName(p.node_id)].filter(Boolean).join(' · ')}</small></td>
                    <td className="r num">{num(p.attempts)}</td>
                    <td><span className="bar"><i><b style={{ width: (p.asr ?? 0) + '%' }} /></i><span className="num">{pct(p.asr)}</span></span></td>
                    <td className="r num">{p.acd === null ? '–' : duration(p.acd)}</td>
                    <td className="r num">{p.pdd === null ? '–' : p.pdd.toFixed(1) + ' s'}</td>
                    <td className="r num">{p.mos === null ? '–' : p.mos.toFixed(2)}</td>
                  </tr>))}</tbody>
              </table></div>
            )}
          </Panel>
          <Panel title="Why calls were not answered" note="Click a reason for the calls behind it">
            {data.failures.length === 0 ? <Empty title="Every call was answered" /> : (
              <ul className="reasons">{data.failures.map((f) => (
                <li key={f.result + f.code}><button type="button" onClick={() => search({ node, result: f.result, code: f.code || undefined, from: data.now - +range * 60000 })}>
                  <span>{f.code ? <><b className="num">{f.code}</b> {f.reason}</> : 'No reply'}</span><span className="num">{num(f.count)}</span>
                  <i><b style={{ width: (100 * f.count) / data.failures[0].count + '%' }} /></i>
                </button></li>))}</ul>
            )}
          </Panel>
        </div>
      )}
    </>
  )
}

/** Says a problem in words: who, how many calls, what, and out of how many. */
function Trouble({ p, server, name }: { p: Trouble; server: string; name: string }) {
  const what = p.result === 'timeout' ? 'got no reply' : `${p.result === 'rejected' ? 'were rejected' : 'failed'} with ${p.code} ${p.reason}`.trim()
  const share = `${Math.round((100 * p.count) / p.total)}% of ${num(p.total)}`
  if (p.kind === 'server') return <><strong>{name}: {num(p.count)} incoming calls {what} in the last hour.</strong> That is {share}.</>
  return <><strong>{p.name || p.ip}: {num(p.count)} calls {p.kind === 'audio' ? 'had poor audio' : what} in the last hour.</strong> That is {share} {p.kind === 'audio' ? 'with a quality report' : 'sent there'}{server && ` from ${server}`}.</>
}

function Kpis({ d }: { d: Data }) {
  const k = d.kpi, p = d.previous
  const delta = (a: number | null, b: number | null, f: (v: number) => string, up: boolean | null) => {
    if (a === null || b === null || p.attempts < 20) return null
    const v = a - b
    const text = f(Math.abs(v))
    if (/^[0.: a-z]*$/.test(text)) return <small>no change</small>
    const good = up === null ? null : v > 0 === up
    return <small className={good === null ? '' : good ? 'up' : 'down'}>{v > 0 ? '▲' : '▼'} {text} <span>vs. period before</span></small>
  }
  const cells: [string, string, string, keyof Kpi, (v: number) => string, boolean | null, (number | null)[] | null][] = [
    ['ASR', 'Answered attempts', pct(k.asr), 'asr', (v) => v.toFixed(1) + ' pts', true, d.series.map((s) => s.asr)],
    ['ACD', 'Average call duration', k.acd === null ? 'n/a' : duration(k.acd), 'acd', duration, null, d.series.map((s) => s.acd)],
    ['NER', 'Delivered by the network', pct(k.ner), 'ner', (v) => v.toFixed(1) + ' pts', true, null],
    ['PDD', 'Delay before ringing', k.pdd === null ? 'n/a' : k.pdd.toFixed(2) + ' s', 'pdd', (v) => v.toFixed(2) + ' s', false, null],
    ['MOS', 'Estimated voice quality', k.mos === null ? 'n/a' : k.mos.toFixed(2), 'mos', (v) => v.toFixed(2), true, null],
    ['Attempts', 'Call attempts', num(k.attempts), 'attempts', num, null, d.series.map((s) => s.attempts)],
  ]
  return (
    <dl className="kpis">{cells.map(([t, long, v, key, f, up, sp]) => (
      <div key={t}><dt><abbr title={long}>{t}</abbr><span>{long}</span></dt><dd className="num">{v}</dd>{delta(k[key], p[key], f, up)}{sp && <Spark values={sp.slice(0, -1)} />}</div>
    ))}</dl>
  )
}
