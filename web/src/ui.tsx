import { useEffect, useRef, useState, type ReactNode } from 'react'
import { outcome, type Tone } from './lib'
import type { Call } from './api'

const shapes: Record<Tone, ReactNode> = {
  good: <path d="M3.5 8.5l3 3 6-7" fill="none" stroke="currentColor" strokeWidth="2.2" />,
  warn: <path d="M8 2l7 12H1z" fill="currentColor" />,
  bad: <path d="M4 4l8 8M12 4l-8 8" fill="none" stroke="currentColor" strokeWidth="2.4" />,
  mute: <circle cx="8" cy="8" r="4" fill="none" stroke="currentColor" strokeWidth="2" />,
  live: <circle cx="8" cy="8" r="5" fill="currentColor" />,
}
export function Mark({ tone }: { tone: Tone }) {
  return <svg className={'mark ' + tone} viewBox="0 0 16 16" aria-hidden="true">{shapes[tone]}</svg>
}
export const Status = ({ tone, children }: { tone: Tone; children: ReactNode }) => <span className="status"><Mark tone={tone} />{children}</span>
export function Outcome({ call }: { call: Call }) {
  const o = outcome(call)
  const showCode = call.state === 'ended' && call.code >= 300 && call.result !== 'canceled'
  return <Status tone={o.tone}>{o.text}{showCode && <span className="dim num">{call.code}</span>}</Status>
}
export function Dir({ dir }: { dir: string }) {
  const t = dir === 'in' ? 'Inbound' : dir === 'out' ? 'Outbound' : 'Other'
  return (
    <span className={'dir ' + dir} title={t}>
      <svg viewBox="0 0 16 16" aria-hidden="true"><path d={dir === 'in' ? 'M13 3L4 12M4 5v7h7' : dir === 'out' ? 'M3 13l9-9M5 4h7v7' : 'M3 8h10'} fill="none" stroke="currentColor" strokeWidth="2" /></svg>
      <span className="sr">{t}</span>
    </span>
  )
}
export function Seg<T extends string>({ label, value, onChange, options }: { label: string; value: T; onChange: (v: T) => void; options: [T, string][] }) {
  return (
    <div className="seg" role="group" aria-label={label}>
      {options.map(([v, t]) => <button key={v} type="button" aria-pressed={v === value} onClick={() => onChange(v)}>{t}</button>)}
    </div>
  )
}
export const Panel = ({ title, note, tools, children, className = '' }: { title?: string; note?: ReactNode; tools?: ReactNode; children: ReactNode; className?: string }) => (
  <section className={'panel ' + className}>
    {title && <header><div><h2>{title}</h2>{note && <p>{note}</p>}</div>{tools}</header>}
    {children}
  </section>
)
export const Problem = ({ children }: { children?: ReactNode }) => children ? <p className="problem" role="alert"><Mark tone="bad" />{children}</p> : null
export const Empty = ({ title, children }: { title: string; children?: ReactNode }) => <div className="empty"><strong>{title}</strong>{children && <p>{children}</p>}</div>

export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => { ref.current?.showModal() }, [])
  return (
    <dialog ref={ref} onClose={onClose} aria-label={title}>
      <header><h2>{title}</h2><button type="button" className="ghost" onClick={() => ref.current?.close()}>Close</button></header>
      {children}
    </dialog>
  )
}
export const Field = ({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) => (
  <label className="field"><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>
)
/** Asks once more in place, instead of a browser confirm box. */
export function Confirm({ label, sure, onYes }: { label: string; sure: string; onYes: () => void }) {
  const [ask, set] = useState(false)
  useEffect(() => { if (ask) { const t = setTimeout(() => set(false), 5000); return () => clearTimeout(t) } }, [ask])
  return ask
    ? <button type="button" className="danger" onClick={() => { set(false); onYes() }}>{sure}</button>
    : <button type="button" className="ghost" onClick={() => set(true)}>{label}</button>
}
export function Copy({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [done, set] = useState('')
  return (
    <button type="button" className="ghost" onClick={async () => {
      try { await navigator.clipboard.writeText(text); set('Copied') } catch { set('Select the text to copy') }
      setTimeout(() => set(''), 1800)
    }}>{done || label}</button>
  )
}
/** A thin meter with its value in text. */
export function Meter({ value, limit = 85, label }: { value: number; limit?: number; label: string }) {
  const v = Math.max(0, Math.min(100, value))
  return (
    <span className={'meter' + (value >= limit ? ' over' : '')} role="img" aria-label={`${label} ${Math.round(value)}%`}>
      <i><b style={{ width: v + '%' }} /></i><span className="num">{Math.round(value)}%</span>
    </span>
  )
}
