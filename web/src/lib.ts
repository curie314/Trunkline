import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { api, type Call } from './api'

// Routes live in the hash, so the app works from any path or file host.
const subscribe = (fn: () => void) => { addEventListener('hashchange', fn); return () => removeEventListener('hashchange', fn) }
export function useRoute() {
  const hash = useSyncExternalStore(subscribe, () => location.hash)
  const [path, search = ''] = hash.replace(/^#\/?/, '').split('?')
  return { path: path || 'overview', params: new URLSearchParams(search) }
}
export const go = (to: string) => { location.hash = '/' + to }

/** Loads path now and every `every` ms, and keeps the last good data on errors. */
export function useApi<T>(path: string | null, every = 0) {
  const [state, set] = useState<{ path: string | null; data?: T; error?: string }>({ path })
  const latest = useRef(path)
  latest.current = path
  const load = useCallback(async () => {
    if (!path) return
    try {
      const data = await api<T>(path)
      if (latest.current === path) set({ path, data })
    } catch (e) {
      if (latest.current === path) set((s) => ({ path, data: s.path === path ? s.data : undefined, error: (e as Error).message }))
    }
  }, [path])
  useEffect(() => {
    load()
    if (!every) return
    const t = setInterval(() => { if (!document.hidden) load() }, every)
    const v = () => { if (!document.hidden) load() }
    document.addEventListener('visibilitychange', v)
    return () => { clearInterval(t); document.removeEventListener('visibilitychange', v) }
  }, [load, every])
  // Old data stays on screen while a new filter loads, so the page does not jump.
  return { data: state.data, error: state.path === path ? state.error : undefined, loading: state.path !== path || (!state.data && !state.error), reload: load }
}

export function useNow(every = 1000) {
  const [now, set] = useState(Date.now)
  useEffect(() => { const t = setInterval(() => set(Date.now()), every); return () => clearInterval(t) }, [every])
  return now
}

const pad = (n: number) => String(Math.floor(n)).padStart(2, '0')
export function duration(sec: number): string {
  sec = Math.max(0, Math.round(sec))
  const h = Math.floor(sec / 3600)
  return h ? `${h}:${pad((sec % 3600) / 60)}:${pad(sec % 60)}` : `${pad(sec / 60)}:${pad(sec % 60)}`
}
export const num = (n: number) => n.toLocaleString('en-US')
export const pct = (v: number | null) => (v === null ? 'n/a' : v.toFixed(1) + '%')
export const clock = (ms: number, secs = true) =>
  new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: secs ? '2-digit' : undefined, hour12: false })
export const day = (ms: number) => new Date(ms).toLocaleDateString([], { month: 'short', day: 'numeric' })
export const isToday = (ms: number) => new Date(ms).toDateString() === new Date().toDateString()
export const when = (ms: number) => (isToday(ms) ? '' : day(ms) + ' ') + clock(ms)
export function ago(ms: number, now: number) {
  const s = Math.max(0, Math.round((now - ms) / 1000))
  if (s < 60) return `${s} s ago`
  if (s < 3600) return `${Math.round(s / 60)} min ago`
  if (s < 86400) return `${Math.round(s / 3600)} h ago`
  return `${Math.round(s / 86400)} d ago`
}
export function bits(v: number) {
  return v >= 1e9 ? (v / 1e9).toFixed(1) + ' Gbit/s' : v >= 1e6 ? (v / 1e6).toFixed(1) + ' Mbit/s' : (v / 1e3).toFixed(0) + ' kbit/s'
}

export type Tone = 'good' | 'warn' | 'bad' | 'mute' | 'live'
export function outcome(c: Call): { tone: Tone; text: string } {
  if (c.state === 'answered') return { tone: 'live', text: 'In call' }
  if (c.state === 'ringing') return { tone: 'live', text: 'Ringing' }
  if (c.state === 'setup') return { tone: 'live', text: 'Connecting' }
  const m: Record<string, [Tone, string]> = {
    completed: ['good', 'Answered'], canceled: ['mute', 'Caller gave up'], busy: ['mute', 'Busy'], noanswer: ['warn', 'No answer'],
    rejected: ['bad', 'Rejected'], failed: ['bad', 'Failed'], timeout: ['bad', 'No reply'], lost: ['warn', 'No hang-up seen'],
  }
  const [tone, text] = m[c.result] ?? ['mute', c.result]
  return { tone, text }
}
export const metricNames: Record<string, { name: string; unit: string; calls?: boolean }> = {
  asr: { name: 'ASR', unit: '%', calls: true }, ner: { name: 'NER', unit: '%', calls: true }, acd: { name: 'ACD', unit: ' s', calls: true },
  pdd: { name: 'Post-dial delay', unit: ' s', calls: true }, mos: { name: 'Voice quality (MOS)', unit: '', calls: true },
  active: { name: 'Active call legs', unit: '' }, capacity: { name: 'Call capacity used', unit: '%' },
  cpu: { name: 'CPU', unit: '%' }, mem: { name: 'Memory', unit: '%' }, disk: { name: 'Disk', unit: '%' }, silent: { name: 'Time without data', unit: ' min' },
}
