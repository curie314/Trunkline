import { useEffect, useRef, useState } from 'react'
import { clock, day, isToday } from './lib'

export interface Series { name: string; color: string; values: (number | null)[] }

function useWidth() {
  const ref = useRef<HTMLDivElement>(null)
  const [w, set] = useState(0)
  useEffect(() => {
    const ro = new ResizeObserver((e) => set(Math.floor(e[0].contentRect.width)))
    ro.observe(ref.current!)
    return () => ro.disconnect()
  }, [])
  return [ref, w] as const
}

function niceMax(v: number) {
  if (v <= 0) return 1
  const p = 10 ** Math.floor(Math.log10(v))
  for (const m of [1, 1.5, 2, 3, 4, 5, 8, 10]) if (v <= m * p) return m * p
  return 10 * p
}

/** Time chart: stacked areas, lines, or stacked columns, with a crosshair. */
export function TimeChart({ ts, step, series, kind, height = 220, max, min = 0, format, onPick, pickLabel, label }: {
  ts: number[]; step: number; series: Series[]; kind: 'area' | 'line' | 'bar'; height?: number; max?: number; min?: number
  format: (v: number) => string; onPick?: (from: number, to: number) => void; pickLabel?: string; label: string
}) {
  const [ref, w] = useWidth()
  const [at, setAt] = useState<number | null>(null)
  const L = 44, R = 10, T = 10, B = 24
  const iw = Math.max(10, w - L - R), ih = height - T - B
  const n = ts.length
  const stacked = kind !== 'line'
  const totals = ts.map((_, i) => stacked ? series.reduce((a, s) => a + (s.values[i] ?? 0), 0) : Math.max(...series.map((s) => s.values[i] ?? 0)))
  const top = max ?? niceMax(Math.max(...totals, 0))
  const slot = iw / Math.max(1, n)
  const x = (i: number) => (kind === 'bar' ? L + slot * (i + 0.5) : L + (n < 2 ? 0 : (iw * i) / (n - 1)))
  const y = (v: number) => T + ih - ((Math.max(min, Math.min(top, v)) - min) / (top - min)) * ih

  const shapes = []
  const base = new Array(n).fill(0)
  for (const [k, s] of series.entries()) {
    if (kind === 'bar') {
      const bw = Math.max(1, Math.min(24, slot - 2))
      shapes.push(<g key={k} fill={s.color}>{s.values.map((v, i) => {
        if (!v) return null
        const y0 = y(base[i]), y1 = y(base[i] + v)
        base[i] += v
        return <rect key={i} x={x(i) - bw / 2} y={y1} width={bw} height={Math.max(0.5, y0 - y1 - (k > 0 ? 1 : 0))} rx={Math.min(3, bw / 3)} />
      })}</g>)
      continue
    }
    // Split at gaps: missing data is not zero.
    const runs: number[][] = []
    let run: number[] = []
    s.values.forEach((v, i) => { if (v === null) { if (run.length) runs.push(run); run = [] } else run.push(i) })
    if (run.length) runs.push(run)
    if (kind === 'area') {
      const lo = [...base]
      s.values.forEach((v, i) => { base[i] += v ?? 0 })
      const hi = [...base]
      shapes.push(<g key={k}>{runs.map((r, j) => {
        const up = r.map((i) => `${x(i).toFixed(1)},${y(hi[i]).toFixed(1)}`)
        const down = [...r].reverse().map((i) => `${x(i).toFixed(1)},${y(lo[i]).toFixed(1)}`)
        return <g key={j}><path d={`M${up.join('L')}L${down.join('L')}Z`} fill={s.color} opacity=".82" /><path d={`M${up.join('L')}`} fill="none" stroke="var(--panel)" strokeWidth="2" /></g>
      })}</g>)
    } else {
      shapes.push(<g key={k}>{runs.map((r, j) => r.length === 1
        ? <circle key={j} cx={x(r[0])} cy={y(s.values[r[0]]!)} r="3" fill={s.color} />
        : <path key={j} d={'M' + r.map((i) => `${x(i).toFixed(1)},${y(s.values[i]!).toFixed(1)}`).join('L')} fill="none" stroke={s.color} strokeWidth="2" strokeLinejoin="round" />)}</g>)
    }
  }

  const ticks = [min, min + (top - min) / 2, top]
  const every = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(iw / 90))))
  const span = n ? ts[n - 1] - ts[0] : 0
  const pick = (cx: number) => {
    const i = kind === 'bar' ? Math.floor((cx - L) / slot) : Math.round(((cx - L) / iw) * (n - 1))
    return Math.max(0, Math.min(n - 1, i))
  }
  const tipLeft = at !== null && x(at) > w / 2
  return (
    <div className="chart" ref={ref}>
      {series.length > 1 && <ul className="legend">{series.map((s) => <li key={s.name}><i style={{ background: s.color }} />{s.name}</li>)}</ul>}
      {w > 0 && n > 0 && (
        <svg width={w} height={height} role="img" aria-label={label} tabIndex={0} className={onPick ? 'pick' : ''}
          onPointerMove={(e) => setAt(pick(e.clientX - e.currentTarget.getBoundingClientRect().left))}
          onPointerLeave={() => setAt(null)} onBlur={() => setAt(null)}
          onClick={(e) => { const i = pick(e.clientX - e.currentTarget.getBoundingClientRect().left); onPick?.(ts[i], ts[i] + step) }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowLeft') setAt((a) => Math.max(0, (a ?? n) - 1))
            else if (e.key === 'ArrowRight') setAt((a) => Math.min(n - 1, (a ?? -1) + 1))
            else if (e.key === 'Enter' && at !== null) onPick?.(ts[at], ts[at] + step)
            else return
            e.preventDefault()
          }}>
          {ticks.map((t) => <g key={t}><line x1={L} x2={w - R} y1={y(t)} y2={y(t)} className="grid" /><text x={L - 8} y={y(t) + 4} textAnchor="end">{format(t)}</text></g>)}
          {ts.map((t, i) => i % every === 0 && x(i) < w - 30 && <text key={t} x={x(i)} y={height - 6} textAnchor={i === 0 && kind !== 'bar' ? 'start' : 'middle'}>{span > 2 * 864e5 ? day(t) : clock(t, false)}</text>)}
          {shapes}
          {at !== null && <line x1={x(at)} x2={x(at)} y1={T} y2={T + ih} className="cross" />}
        </svg>
      )}
      {at !== null && ts[at] !== undefined && (
        <div className="tip" style={tipLeft ? { right: w - x(at) + 12 } : { left: x(at) + 12 }}>
          <strong>{isToday(ts[at]) ? '' : day(ts[at]) + ' '}{clock(ts[at], false)}</strong>
          {series.map((s) => <div key={s.name}><i style={{ background: s.color }} />{s.name}<b className="num">{s.values[at] === null ? 'no data' : format(s.values[at]!)}</b></div>)}
          {onPick && <em>{pickLabel}</em>}
        </div>
      )}
    </div>
  )
}

export function Spark({ values, color = 'var(--dim)' }: { values: (number | null)[]; color?: string }) {
  const v = values.filter((x): x is number => x !== null)
  if (v.length < 2) return <svg className="spark" />
  const lo = Math.min(...v), hi = Math.max(...v), r = hi - lo || 1
  let pen = 'M'
  const d = values.map((x, i) => {
    if (x === null) { pen = 'M'; return '' }
    const p = `${pen}${((i / (values.length - 1)) * 100).toFixed(1)},${(22 - ((x - lo) / r) * 20).toFixed(1)}`
    pen = 'L'
    return p
  }).join('')
  return <svg className="spark" viewBox="0 0 100 24" preserveAspectRatio="none" aria-hidden="true"><path d={d} fill="none" stroke={color} strokeWidth="1.5" vectorEffect="non-scaling-stroke" /></svg>
}
