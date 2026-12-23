import { useState, type FormEvent } from 'react'
import { api, isDemo, query, type Activity, type Customer, type User } from '../api'
import { useApp } from '../App'
import { useApi, when } from '../lib'
import { Confirm, Copy, Dialog, Empty, Field, Panel, Problem, Status } from '../ui'

export function Settings() {
  const { admin, me, reloadMe } = useApp()
  if (isDemo) return <Empty title="Accounts are managed here">In the installed version an administrator adds users here. Each user sees only their own company's servers and calls.</Empty>
  return <>{admin && <People meId={me.user.id} />}<Password /><PhoneCode on={me.user.totp} onChange={reloadMe} />{admin && <ActivityLog />}{me.version && <p className="dim">Trunkline {me.version}, free software under the GNU AGPL 3. <a href="https://github.com/curie314/Trunkline" target="_blank" rel="noreferrer">Source code</a></p>}</>
}

const accessName = (u: User) => (u.role === 'admin' ? 'Administrator' : u.traces ? 'Calls and traces' : 'Figures only')

function ActivityLog() {
  const [q, setQ] = useState('')
  const [older, setOlder] = useState<{ q: string; items: Activity[]; more: boolean }>({ q: '', items: [], more: false })
  const [err, setErr] = useState('')
  const { data, error } = useApi<{ items: Activity[]; more: boolean }>('/activity' + query({ q }))
  const tail = older.q === q && older.items.length ? older : null
  const rows = [...(data?.items ?? []), ...(tail?.items ?? [])]
  const more = async () => {
    try {
      const d = await api<{ items: Activity[]; more: boolean }>('/activity' + query({ q, before: rows[rows.length - 1].id }))
      setOlder({ q, items: [...(tail?.items ?? []), ...d.items], more: d.more })
    } catch (e) { setErr((e as Error).message) }
  }
  return (
    <Panel title="Activity" note="Who signed in, searched for a number, opened or exported calls, or changed a setting. The same search or trace within ten minutes is noted once. Kept for a year unless the server is set otherwise."
      tools={<input type="search" aria-label="Filter activity" placeholder="User, number or action" value={q} onChange={(e) => setQ(e.target.value)} />}>
      <Problem>{err || error}</Problem>
      {data && !rows.length ? <Empty title="Nothing matches" /> : <div className="scroll"><table className="activity"><thead><tr><th>Time</th><th>User</th><th>Action</th><th>Details</th><th>From address</th></tr></thead><tbody>{rows.map((a) => (
        <tr key={a.id}><td className="num">{when(a.ts)}</td><td>{a.user}</td><td>{a.action}</td><td className="wrap">{a.detail}</td><td className="num">{a.ip}</td></tr>))}</tbody></table></div>}
      {(tail ? tail.more : data?.more) && <button type="button" onClick={more}>Show older</button>}
    </Panel>
  )
}

function NewPassword({ user, onClose, onDone }: { user: User; onClose: () => void; onDone: () => void }) {
  const [error, setError] = useState('')
  const save = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    try { await api('/users/' + user.id, 'PUT', { password: new FormData(e.currentTarget).get('password') }); onDone() } catch (e) { setError((e as Error).message) }
  }
  return (
    <Dialog title={'New password for ' + user.username} onClose={onClose}>
      <form onSubmit={save}>
        <Field label="New password" hint="At least 10 characters. This signs the user out everywhere."><input name="password" type="password" required minLength={10} maxLength={72} autoComplete="new-password" autoFocus /></Field>
        <Problem>{error}</Problem>
        <div className="actions"><button className="primary">Set password</button></div>
      </form>
    </Dialog>
  )
}

function People({ meId }: { meId: number }) {
  const users = useApi<User[]>('/users')
  const cos = useApi<Customer[]>('/customers')
  const [role, setRole] = useState('traces')
  const [reset, setReset] = useState<User | null>(null)
  const [error, setError] = useState('')
  const run = async (p: Promise<unknown>) => { setError(''); try { await p; users.reload(); cos.reload(); return true } catch (e) { setError((e as Error).message); return false } }
  const form = (fn: (f: Record<string, string>) => Promise<unknown>) => async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const el = e.currentTarget
    if (await run(fn(Object.fromEntries(new FormData(el)) as Record<string, string>))) el.reset()
  }
  const list = cos.data ?? []
  return (
    <>
      <Problem>{error || users.error}</Problem>
      <Panel title="Users" note="Administrators change everything. The others see their own company only: calls and traces, or figures only, where phone numbers are partly hidden.">
        <div className="scroll"><table><thead><tr><th>Name</th><th>Access</th><th>Company</th><th>Phone code</th><th></th></tr></thead><tbody>{(users.data ?? []).map((u) => (
          <tr key={u.id}><td>{u.username}</td><td>{u.role === 'admin' ? 'Administrator' : <select aria-label={'Access of ' + u.username} value={u.traces ? 'traces' : 'figures'} onChange={(e) => run(api('/users/' + u.id, 'PUT', { traces: e.target.value === 'traces' }))}><option value="traces">{accessName({ ...u, traces: true })}</option><option value="figures">{accessName({ ...u, traces: false })}</option></select>}</td><td>{u.customer || 'All'}</td><td>{u.totp ? <Status tone="good">On</Status> : <Status tone="mute">Off</Status>}</td><td className="r">{u.id === meId ? <span className="dim">You</span> : <>{u.totp && <Confirm label="Turn off phone code" sure="Turn it off, the phone is lost" onYes={() => run(api('/users/' + u.id, 'PUT', { clear_totp: true }))} />}<button type="button" className="ghost" onClick={() => setReset(u)}>New password</button><Confirm label="Remove" sure="Remove user" onYes={() => run(api('/users/' + u.id, 'DELETE'))} /></>}</td></tr>))}</tbody></table></div>
        <form className="inline" onSubmit={form((f) => api('/users', 'POST', { username: f.username, password: f.password, role: role === 'admin' ? 'admin' : 'viewer', traces: role !== 'figures', customer_id: role !== 'admin' ? +(f.customer ?? list[0]?.id) || null : null }))}>
          <Field label="Username"><input name="username" required autoComplete="off" /></Field>
          <Field label="Password"><input name="password" type="password" required minLength={10} maxLength={72} autoComplete="new-password" placeholder="At least 10 characters" /></Field>
          <Field label="Access"><select value={role} onChange={(e) => setRole(e.target.value)}><option value="traces">Calls and traces</option><option value="figures">Figures only</option><option value="admin">Administrator</option></select></Field>
          {role !== 'admin' && list.length > 1 && <Field label="Company"><select name="customer">{list.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}</select></Field>}
          <button className="primary">Add user</button>
        </form>
      </Panel>
      {reset && <NewPassword user={reset} onClose={() => setReset(null)} onDone={() => { setReset(null); users.reload() }} />}
      <Panel title="Companies" note="One is enough for your own servers. Add more to give several companies separate accounts on this installation.">
        <div className="scroll"><table><thead><tr><th>Name</th><th className="r">Servers</th><th className="r">Users</th><th></th></tr></thead><tbody>{list.map((c) => (
          <tr key={c.id}><td>{c.name}</td><td className="r num">{c.servers}</td><td className="r num">{c.users}</td><td className="r">{list.length > 1 && c.servers === 0 && <Confirm label="Remove" sure="Remove with its users" onYes={() => run(api('/customers/' + c.id, 'DELETE'))} />}</td></tr>))}</tbody></table></div>
        <form className="inline" onSubmit={form((f) => api('/customers', 'POST', { name: f.name }))}><Field label="New company"><input name="name" required /></Field><button>Add company</button></form>
      </Panel>
    </>
  )
}

function Password() {
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null)
  const save = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const el = e.currentTarget
    const f = new FormData(el)
    try { await api('/password', 'POST', { current: f.get('current'), password: f.get('password') }); el.reset(); setMsg({ ok: true, text: 'Password changed. Your other sessions were signed out.' }) } catch (e) { setMsg({ ok: false, text: (e as Error).message }) }
  }
  return (
    <Panel title="Your password">
      <form className="inline" onSubmit={save}>
        <Field label="Current password"><input name="current" type="password" required autoComplete="current-password" /></Field>
        <Field label="New password"><input name="password" type="password" required minLength={10} maxLength={72} autoComplete="new-password" /></Field>
        <button className="primary">Change password</button>
      </form>
      {msg && (msg.ok ? <Status tone="good">{msg.text}</Status> : <Problem>{msg.text}</Problem>)}
    </Panel>
  )
}

/** Sets up or turns off the second sign-in step. */
export function PhoneCode({ on, onChange }: { on: boolean; onChange: () => void }) {
  const [setup, setSetup] = useState<{ secret: string; size: number; path: string } | null>(null)
  const [codes, setCodes] = useState<string[] | null>(null)
  const [error, setError] = useState('')
  const send = (fn: (f: FormData) => Promise<void>) => async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const el = e.currentTarget
    setError('')
    try { await fn(new FormData(el)); el.reset() } catch (e) { setError((e as Error).message) }
  }
  const password = <Field label="Your password"><input name="password" type="password" required autoComplete="current-password" /></Field>
  const code = (label: string) => <Field label={label}><input name="code" required autoComplete="one-time-code" /></Field>
  if (codes) return (
    <Panel title="Keep these recovery codes" note="Each one signs you in once if you lose your phone. They are not shown again.">
      <div className="code"><pre>{codes.join('\n')}</pre><Copy text={codes.join('\n')} /></div>
      <div className="actions after"><button type="button" className="primary" onClick={() => { setCodes(null); setSetup(null); onChange() }}>I have saved them</button></div>
    </Panel>)
  if (setup) return (
    <Panel title="Scan this with an authenticator app" note="Any app works, such as Google Authenticator, Microsoft Authenticator, Aegis or 1Password.">
      <svg className="qr" viewBox={`-4 -4 ${setup.size + 8} ${setup.size + 8}`} role="img" aria-label="QR code for the authenticator app" shapeRendering="crispEdges"><rect x="-4" y="-4" width="100%" height="100%" fill="#fff" /><path d={setup.path} fill="#000" /></svg>
      <p>Cannot scan? Type this key into the app: <code className="key">{setup.secret.match(/.{1,4}/g)!.join(' ')}</code></p>
      <form className="inline" onSubmit={send(async (f) => { setCodes((await api<{ recovery: string[] }>('/totp/enable', 'POST', { code: f.get('code') })).recovery) })}>
        {code('The 6 digits the app shows now')}<button className="primary">Turn on</button><button type="button" onClick={() => { setSetup(null); setError('') }}>Cancel</button></form>
      <Problem>{error}</Problem>
    </Panel>)
  return (
    <Panel title="Phone code" note={on ? 'On. Signing in needs your password and a code from your phone.' : 'Off. With it, a stolen password alone is not enough to sign in.'}>
      {on
        ? <form className="inline" onSubmit={send(async (f) => { await api('/totp/disable', 'POST', { password: f.get('password'), code: f.get('code') }); onChange() })}>{password}{code('Phone code or recovery code')}<button>Turn off</button></form>
        : <form className="inline" onSubmit={send(async (f) => { setSetup(await api('/totp/start', 'POST', { password: f.get('password') })) })}>{password}<button className="primary">Set up</button></form>}
      <Problem>{error}</Problem>
    </Panel>)
}
