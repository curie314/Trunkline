import { createContext, useCallback, useContext, useEffect, useState, type FormEvent } from 'react'
import { api, ApiError, isDemo, whenSignedOut, type AlertEvent, type Me, type Node } from './api'
import { useApi, useRoute } from './lib'
import { Field, Problem } from './ui'
import { Overview } from './pages/Overview'
import { LiveCalls } from './pages/LiveCalls'
import { Calls } from './pages/Calls'
import { TracePage } from './pages/Trace'
import { Queues } from './pages/Queues'
import { Phones } from './pages/Phones'
import { Servers } from './pages/Servers'
import { Alerts } from './pages/Alerts'
import { PhoneCode, Settings } from './pages/Settings'

interface Ctx { me: Me; reloadMe: () => void; admin: boolean; traces: boolean; nodes: Node[]; servers: Node[]; reloadNodes: () => void; node: string; setNode: (v: string) => void; nodeName: (id: number) => string }
const Context = createContext<Ctx>(null!)
export const useApp = () => useContext(Context)

export function Logo() {
  return <svg className="logo" viewBox="0 0 32 32" aria-hidden="true"><path d="M8 4v24M24 4v24M8 11h13M24 21H11" fill="none" stroke="currentColor" strokeWidth="3" /><path d="M17 6.5l5 4.500-5 4.500zM15 16.500l-5 4.500 5 4.500z" fill="currentColor" /></svg>
}

export function App() {
  const [me, setMe] = useState<Me | null | undefined>()
  const [error, setError] = useState('')
  const load = useCallback(() => {
    setError('')
    api<Me>('/me').then(setMe).catch((e) => (e instanceof ApiError && e.status === 401 ? setMe(null) : setError(e.message)))
  }, [])
  useEffect(() => { whenSignedOut(() => setMe(null)); load() }, [load])
  if (error) return <main className="login"><Problem>{error}</Problem><button onClick={load}>Try again</button></main>
  if (me === undefined) return null
  if (me === null) return <Login onDone={load} />
  if (me.must_enroll) return <main className="login enroll"><div><div className="brand"><Logo />Trunkline</div><p>Your administrator asks everyone to sign in with a phone code as well as a password. Set it up to go on.</p><PhoneCode on={false} onChange={load} /><button type="button" className="ghost" onClick={() => api('/logout', 'POST', {}).finally(() => setMe(null))}>Sign out</button></div></main>
  return <Shell me={me} reload={load} onSignOut={() => api('/logout', 'POST', {}).finally(() => setMe(null))} />
}

function Login({ onDone }: { onDone: () => void }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [needCode, setNeedCode] = useState(false)
  const submit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const f = new FormData(e.currentTarget)
    setBusy(true)
    setError('')
    try {
      await api('/login', 'POST', { username: f.get('username'), password: f.get('password'), code: f.get('code') ?? '' })
      onDone()
    } catch (e) {
      if (e instanceof ApiError && e.needCode) setNeedCode(true)
      else setError((e as Error).message)
    }
    setBusy(false)
  }
  return (
    <main className="login">
      <form onSubmit={submit}>
        <div className="brand"><Logo />Trunkline</div>
        <h1>Sign in</h1>
        <Field label="Username"><input name="username" autoComplete="username" autoFocus required /></Field>
        <Field label="Password"><input name="password" type="password" autoComplete="current-password" required /></Field>
        {needCode && <Field label="Phone code" hint="The 6 digits from your authenticator app, or a recovery code"><input name="code" autoComplete="one-time-code" autoFocus required /></Field>}
        <Problem>{error}</Problem>
        <button className="primary" disabled={busy}>{busy ? 'Signing in' : 'Sign in'}</button>
      </form>
    </main>
  )
}

const pages: [string, string][] = [
  ['overview', 'Overview'], ['live', 'Live calls'], ['calls', 'Call search'], ['queues', 'Queues'],
  ['phones', 'Phones'], ['servers', 'Servers'], ['alerts', 'Alerts'], ['account', 'Account'],
]

function Shell({ me, reload: reloadMe, onSignOut }: { me: Me; reload: () => void; onSignOut: () => void }) {
  const route = useRoute()
  const [node, setNode] = useState('')
  const { data: nodes, reload } = useApi<Node[]>('/nodes', 10000)
  const { data: alerts } = useApi<{ events: AlertEvent[] }>('/alerts', 15000)
  const all = nodes ?? []
  const servers = all.filter((n) => n.kind === 'server')
  const open = alerts?.events.filter((e) => !e.closed).length ?? 0
  const [page, id] = route.path.split('/')
  const title = page === 'call' ? 'Call trace' : page === 'account' && me.user.role === 'admin' ? 'Settings' : pages.find((p) => p[0] === page)?.[1] ?? 'Overview'
  useEffect(() => { if (!isDemo) document.title = `${title} · Trunkline` }, [title])
  useEffect(() => { scrollTo(0, 0) }, [route.path])
  const scoped = ['overview', 'live', 'calls', 'queues', 'phones'].includes(page)

  return (
    <Context value={{ me, reloadMe, admin: me.user.role === 'admin', traces: me.user.traces, nodes: all, servers, reloadNodes: reload, node, setNode, nodeName: (id) => all.find((n) => n.id === id)?.name ?? '' }}>
      <nav aria-label="Main">
        <div className="brand"><Logo />Trunkline</div>
        <ul>
          {pages.map(([p, t]) => (
            <li key={p}><a href={'#/' + p} aria-current={p === page || (p === 'calls' && page === 'call') ? 'page' : undefined}>
              {p === 'account' && me.user.role === 'admin' ? 'Settings' : t}{p === 'alerts' && open > 0 && <b className="count">{open}</b>}
            </a></li>
          ))}
        </ul>
        <div className="who"><span>{me.user.username}</span>{!isDemo && <button type="button" onClick={onSignOut}>Sign out</button>}</div>
      </nav>
      <main>
        {me.demo && <p className="demo">Sample data. Every company, number and call here is made up.{isDemo && ' Live calls replay a five-minute recording, and call search holds the last 40 minutes.'}</p>}
        <div className="top">
          <h1>{title}</h1>
          {scoped && servers.length + (page === 'calls' ? all.length - servers.length : 0) > 1 && (
            <select aria-label="Server" value={node} onChange={(e) => setNode(e.target.value)}>
              <option value="">All servers</option>
              {servers.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
              {(page === 'calls' || all.some((n) => String(n.id) === node && n.kind === 'import')) && all.length > servers.length && (
                <optgroup label="Opened capture files">{all.filter((n) => n.kind === 'import').map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}</optgroup>
              )}
            </select>
          )}
        </div>
        {page === 'live' ? <LiveCalls /> : page === 'calls' ? <Calls params={route.params} /> : page === 'call' ? <TracePage id={id} key={id} />
          : page === 'queues' ? <Queues /> : page === 'phones' ? <Phones /> : page === 'servers' ? <Servers /> : page === 'alerts' ? <Alerts />
          : page === 'account' ? <Settings /> : <Overview />}
      </main>
    </Context>
  )
}
