export type Rate = number | null
export interface Kpi { attempts: number; answered: number; minutes: number; asr: Rate; ner: Rate; acd: Rate; pdd: Rate; mos: Rate }
export interface Call {
  id: number; node_id: number; call_id: string; from_user: string; from_host: string; to_user: string; to_host: string
  src: string; dst: string; peer_ip: string; peer: string; direction: 'in' | 'out' | 'other'
  start: number; ring: number; answer: number; end: number; state: 'setup' | 'ringing' | 'answered' | 'ended'
  result: string; code: number; reason: string; ended_by: string; codec: string; user_agent: string
  mos: number; jitter: number; loss: number; reports: number
  also?: number[] // other servers that recorded the same leg
}
/** One call in the search: its first leg, and all its legs when there are more. */
export interface CallRow extends Call { legs?: (Call & { match: boolean })[]; certain: boolean }
export interface Trouble { kind: 'peer' | 'server' | 'audio'; node_id: number; ip: string; name: string; dir: string; result: string; code: number; reason: string; count: number; total: number }
export interface Problems { problems: Trouble[]; more: number; legs: number }
export interface Point { ts: number; attempts: number; answered: number; asr: Rate; acd: Rate; in: number | null; out: number | null; other: number | null }
export interface Peer extends Kpi { node_id: number; ip: string; name: string }
export interface Failure { result: string; code: number; reason: string; count: number }
export interface Overview { now: number; step: number; kpi: Kpi; previous: Kpi; series: Point[]; peers: Peer[]; failures: Failure[] }
export interface Live { now: number; calls: Call[]; total: number; in: number; out: number; other: number; answered: number; ringing: number; setup: number }
export interface Metrics { ts: number; cpu: number; load1: number; mem: number; disk: number; rx: number; tx: number; cores: number; uptime: number }
export interface Node {
  id: number; customer_id: number; customer: string; name: string; platform: string; kind: 'server' | 'import'
  capture_id: number; source_ip: string; sip_ips: string; max_calls: number; created_at: number; calls: number
  last_sip: number; last_agent: number; status: 'ok' | 'offline' | 'waiting' | 'import'; metrics: Metrics | null; hour: Kpi
  peers: { ip: string; name: string }[]; queue_error: string
}
export interface Message {
  id: number; call_id: string; ts: number; src: string; dst: string; proto: number; raw: string
  method: string; code: number; label: string; cseq: number; sdp: boolean; repeat: boolean
  on?: string[] // the servers that recorded it
}
export interface Finding { level: 'critical' | 'warning' | 'info'; title: string; text: string }
export interface Quality { ts: number; src: string; dst: string; jitter: number; loss: number; mos: number }
export interface Trace {
  call: Call; related: Call[]; related_certain: boolean; messages: Message[]; quality: Quality[]
  findings: Finding[]; hosts: Record<string, string>; server: string
  seen?: Call[]; servers?: Record<string, string>
}
export interface Reg { node_id: number; aor: string; contact: string; user_agent: string; src: string; ts: number; expires: number; code: number; reason: string; call_id: string }
export interface Member { name: string; state: string; taken: number; last_call: number }
export interface Queue {
  node_id: number; ts: number; name: string; waiting: number; longest: number; completed: number; abandoned: number
  hold: number; talk: number; sl_target: number; sl: number; members: Member[]
}
export interface Rule { id: number; node_id: number | null; metric: string; op: '<' | '>'; threshold: number; window_min: number; min_calls: number; enabled: boolean; webhook?: string }
export interface AlertEvent { id: number; rule_id: number; node_id: number; opened: number; closed: number; value: number; metric: string; op: string; threshold: number }
export interface User { id: number; username: string; role: 'admin' | 'viewer'; customer_id: number | null; customer: string; traces: boolean; totp: boolean }
export interface Activity { id: number; ts: number; user: string; ip: string; action: string; detail: string }
export interface Customer { id: number; name: string; servers: number; users: number }
export interface Me { user: User; demo: boolean; hep_port: string; pin: string; local_only: boolean; docker: boolean; must_enroll: boolean; version: string }

export class ApiError extends Error {
  constructor(public status: number, message: string, public needCode = false) { super(message) }
}

let onSignedOut = () => {}
export const whenSignedOut = (fn: () => void) => { onSignedOut = fn }

export const isDemo = import.meta.env.MODE === 'demo'

export async function api<T>(path: string, method = 'GET', body?: unknown): Promise<T> {
  if (import.meta.env.MODE === 'demo') {
    const { demoApi } = await import('./demo')
    return demoApi(path, method) as Promise<T>
  }
  const form = body instanceof FormData
  let res: Response
  try {
    res = await fetch('/api' + path, {
      method,
      headers: body && !form ? { 'Content-Type': 'application/json' } : undefined,
      body: form ? body : body ? JSON.stringify(body) : undefined,
    })
  } catch {
    throw new ApiError(0, 'The monitoring server cannot be reached.')
  }
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    if (res.status === 401 && path !== '/login') onSignedOut()
    throw new ApiError(res.status, data.error ?? `The server answered ${res.status}.`, !!data.need_code)
  }
  return data
}

export function query(p: Record<string, string | number | undefined | null>): string {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== null && v !== '') q.set(k, String(v))
  const s = q.toString()
  return s ? '?' + s : ''
}
