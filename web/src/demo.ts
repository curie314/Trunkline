// Backs the click-through demo: the same interface over a recording of the
// server's own sample traffic, moved to the present. No server is involved.
import type { Call, CallRow, Kpi, Live, Overview, Problems, Queue, Reg, Trace, Trouble } from './api'

interface Base {
  T: number; nodes: { id: number; last_sip: number; last_agent: number; calls: number }[]
  alerts: { events: { opened: number }[]; rules: unknown[] }; queues: { now: number; queues: Queue[] }; regs: { now: number; regs: Reg[] }
  overview: Record<string, Overview>; metrics: Record<string, { step: number; points: { ts: number }[] }>
  regtrace: Record<string, { messages: { ts: number }[]; hosts: Record<string, string> }>
}
const REPLAY = 5 * 60000 // the recording runs this long past T
const opened = Date.now()
const cache = new Map<string, Promise<unknown>>()
function file<T>(name: string): Promise<T> {
  if (!cache.has(name)) cache.set(name, fetch('demo/' + name).then((r) => { if (!r.ok) throw new Error('The sample data did not load.'); return r.json() }))
  return cache.get(name) as Promise<T>
}

const avg = (v: number[]) => (v.length ? v.reduce((a, b) => a + b, 0) / v.length : null)
function kpi(l: Call[]): Kpi {
  const answered = l.filter((c) => c.answer).length
  const settled = l.filter((c) => c.answer || c.state === 'ended').length
  const talk = l.filter((c) => c.result === 'completed' && c.answer).map((c) => (c.end - c.answer) / 1000)
  const ok = l.filter((c) => c.answer || ['busy', 'noanswer', 'canceled'].includes(c.result)).length
  return { attempts: l.length, answered, minutes: talk.reduce((a, b) => a + b, 0) / 60, asr: settled ? (100 * answered) / settled : null, ner: settled ? (100 * ok) / settled : null,
    acd: avg(talk), pdd: avg(l.filter((c) => c.ring).map((c) => (c.ring - c.start) / 1000)), mos: avg(l.filter((c) => c.reports).map((c) => c.mos)) }
}

export async function demoApi(url: string, method: string): Promise<unknown> {
  if (method !== 'GET') throw new Error('This is a demo, so nothing can be changed.')
  const [path, search = ''] = url.split('?')
  const q = new URLSearchParams(search)
  if (path === '/me') return { user: { id: 1, username: 'Sample admin', role: 'admin', customer_id: null, customer: '', traces: true, totp: false }, demo: true, hep_port: '', pin: '', local_only: false, docker: false, must_enroll: false, version: '' }
  const base = await file<Base>('base.json')
  const now = Date.now()
  const at = base.T + ((now - opened) % REPLAY) // where the replay stands
  const shift = now - at
  const past = now - base.T // for figures recorded once, at T
  const node = q.get('node') ?? ''

  /** The call as it looked at this moment of the replay, or null. */
  const view = (c: Call): Call | null => {
    if (c.start > at) return null
    const x = { ...c }
    if (!x.end || x.end > at) Object.assign(x, { end: 0, result: '', ended_by: '', code: 0, reason: '', state: 'answered' })
    if (x.answer > at) x.answer = 0
    if (x.ring > at) x.ring = 0
    if (!x.end && !x.answer) Object.assign(x, { state: x.ring ? 'ringing' : 'setup', reports: 0 })
    for (const k of ['start', 'ring', 'answer', 'end'] as const) if (x[k]) x[k] += shift
    return x
  }
  const calls = async () => (await file<Call[]>('calls.json')).map(view).filter((c): c is Call => !!c && (!node || String(c.node_id) === node))

  if (path === '/live') {
    const l = (await calls()).filter((c) => c.state !== 'ended')
    const n = (f: (c: Call) => boolean) => l.filter(f).length
    return { now, calls: l.sort((a, b) => b.start - a.start), total: l.length, in: n((c) => c.direction === 'in'), out: n((c) => c.direction === 'out'), other: 0,
      answered: n((c) => c.state === 'answered'), ringing: n((c) => c.state === 'ringing'), setup: n((c) => c.state === 'setup') } satisfies Live
  }
  if (path === '/overview') {
    const o = base.overview[`${node}|${q.get('dir') ?? ''}|${q.get('range')}`]
    return { ...o, now, series: o.series.map((p) => ({ ...p, ts: p.ts + past })) }
  }
  if (path === '/nodes') {
    const l = (await file<Call[]>('calls.json')).map(view)
    return base.nodes.map((n) => ({ ...n, last_sip: now, last_agent: now, calls: l.filter((c) => c && c.state !== 'ended' && c.node_id === n.id).length }))
  }
  if (path === '/problems') {
    const l = (await calls()).filter((c) => c.start >= now - 3600000 && c.direction === 'out')
    const names = new Map(l.map((c) => [c.peer_ip, c.peer]))
    const problems: Trouble[] = []
    for (const n of base.nodes) for (const [ip, name] of names) {
      const all = l.filter((c) => c.node_id === n.id && c.peer_ip === ip)
      for (const code of new Set(all.filter((c) => c.result === 'failed').map((c) => c.code))) {
        const bad = all.filter((c) => c.result === 'failed' && c.code === code)
        if (bad.length >= 5 && bad.length * 5 >= all.length) problems.push({ kind: 'peer', node_id: n.id, ip, name, dir: 'out', result: 'failed', code, reason: bad[0].reason, count: bad.length, total: all.length })
      }
    }
    return { problems: problems.sort((a, b) => b.count - a.count).slice(0, 3), more: 0, legs: l.length } satisfies Problems
  }
  if (path === '/alerts') return { ...base.alerts, events: base.alerts.events.map((e, i) => ({ ...e, opened: opened - (4 + i) * 60000 })) }
  if (path === '/queues') return { now, queues: base.queues.queues.filter((x) => !node || String(x.node_id) === node).map((x) => ({ ...x, ts: now })) }
  if (path === '/regs') return { now, regs: base.regs.regs.filter((r) => !node || String(r.node_id) === node).map((r) => ({ ...r, ts: r.ts + past, expires: r.expires && r.expires + past })) }
  if (path === '/regs/trace') {
    const t = base.regtrace[`${node}|${q.get('call_id')}`]
    return { ...t, messages: t.messages.map((m) => ({ ...m, ts: m.ts + past * 1000 })) }
  }
  let m = /^\/nodes\/(\d+)\/metrics$/.exec(path)
  if (m) {
    const s = base.metrics[`${m[1]}|${q.get('range')}`]
    return { ...s, points: s.points.map((p) => ({ ...p, ts: p.ts + past })) }
  }
  m = /^\/calls\/(\d+)$/.exec(path)
  if (m) {
    const all = await file<Record<string, Trace>>(`t${+m[1] % 40}.json`)
    const t = all[m[1]]
    const call = t && view(t.call)
    if (!call) throw new Error('This call is not in the sample.')
    return { ...t, call, related: t.related.map(view).filter(Boolean), findings: call.end ? t.findings : [],
      messages: t.messages.filter((x) => x.ts / 1000 <= at).map((x) => ({ ...x, ts: x.ts + shift * 1000 })), quality: t.quality.filter((x) => x.ts <= at).map((x) => ({ ...x, ts: x.ts + shift })) }
  }
  if (path === '/calls') {
    const has = (v: string, k: string) => v.toLowerCase().includes((q.get(k) ?? '').trim().toLowerCase())
    const r = q.get('result') ?? ''
    const len = (c: Call) => (c.answer && c.end ? (c.end - c.answer) / 1000 : -1)
    const l = (await calls()).filter((c) =>
      (!q.get('last') || c.start >= now - +q.get('last')! * 60000) && ['call_id', 'from_user', 'to_user', 'src', 'dst'].some((k) => has(String(c[k as keyof Call]), 'q')) &&
      (!q.get('from') || c.start >= +q.get('from')!) && (!q.get('to') || c.start < +q.get('to')!) &&
      (has(c.from_user, 'number') || has(c.to_user, 'number')) && has(c.from_user, 'caller') && has(c.to_user, 'callee') && has(c.call_id, 'call_id') &&
      (has(c.src, 'ip') || has(c.dst, 'ip')) && (!q.get('dir') || c.direction === q.get('dir')) && (!q.get('code') || c.code === +q.get('code')!) &&
      (!q.get('min') || len(c) >= +q.get('min')!) && (!q.get('max') || (len(c) >= 0 && len(c) <= +q.get('max')!)) &&
      (!r || (r === 'answered' ? c.answer > 0 : r === 'unanswered' ? !c.answer && c.state === 'ended' : r === 'active' ? c.state !== 'ended' : r === 'poor' ? c.reports > 0 && c.mos < 3.6 : c.result === r)))
      .sort((a, b) => b.start - a.start)
    // The recording names the first leg of each call, so no guess is needed.
    const all = (await calls()) as (Call & { related_id?: string })[]
    const first = (c: Call & { related_id?: string }) => (c.related_id && all.some((x) => x.node_id === c.node_id && x.call_id === c.related_id) ? c.related_id : c.call_id)
    const found = new Set(l.map((c) => c.id))
    const groups = new Map<string, (Call & { match: boolean })[]>()
    for (const c of all) { const k = c.node_id + first(c); groups.set(k, [...(groups.get(k) ?? []), { ...c, match: found.has(c.id) }]) }
    const rows: CallRow[] = [...groups.values()].filter((g) => g.some((c) => c.match)).map((g) => {
      g.sort((a, b) => a.start - b.start)
      return { ...g[0], certain: true, legs: g.length > 1 ? g : undefined }
    }).sort((a, b) => b.start - a.start)
    const i = +(q.get('after') ?? 0)
    return { calls: rows.slice(i, i + 100), next: i + 100 < rows.length ? String(i + 100) : '', summary: kpi(l), week: false }
  }
  throw new Error('This part is not in the demo.')
}
