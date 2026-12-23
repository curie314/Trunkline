import { useState, type FormEvent } from 'react'
import { api, isDemo, query, type Customer, type Metrics, type Node } from '../api'
import { useApp } from '../App'
import { TimeChart } from '../charts'
import { ago, bits, duration, pct, useApi, useNow } from '../lib'
import { Confirm, Copy, Dialog, Empty, Field, Meter, Panel, Problem, Seg, Status } from '../ui'

const platformName: Record<string, string> = { asterisk: 'Asterisk', freepbx: 'FreePBX', freeswitch: 'FreeSWITCH', kamailio: 'Kamailio', opensips: 'OpenSIPS', other: 'Other SIP server' }

export function Servers() {
  const { servers, admin, reloadNodes, nodes } = useApp()
  const now = useNow(5000)
  const [edit, setEdit] = useState<Node | 'new' | null>(null)
  const [install, setInstall] = useState<{ node: Node | null; key: string; freepbx: boolean } | null>(null)
  const [open, setOpen] = useState(0)
  const many = new Set(nodes.map((n) => n.customer_id)).size > 1
  return (
    <>
      {admin && !isDemo && <div className="filters"><button type="button" className="primary" onClick={() => setEdit('new')}>Add a server</button></div>}
      {servers.length === 0 && <Empty title="No servers yet">{admin ? 'Add your Asterisk server, then run one command on it to connect it.' : 'Ask your administrator to add one.'}</Empty>}
      {servers.map((n) => {
        const m = n.metrics
        return (
          <section key={n.id} className="panel server">
            <header>
              <div><h2>{n.name}</h2><p>{platformName[n.platform]}{many && ' · ' + n.customer}{m && n.status === 'ok' ? ` · up ${Math.floor(m.uptime / 86400)} days` : ''}</p></div>
              {n.status === 'ok' ? <Status tone="good">Connected</Status> : n.status === 'offline' ? <Status tone="bad">No contact since {ago(n.last_agent, now)}</Status> : <Status tone="warn">Waiting for first data</Status>}
            </header>
            <dl>
              <div><dt>Active call legs</dt><dd className="num">{n.calls}{n.max_calls > 0 && <small> of {n.max_calls}</small>}</dd></div>
              {m && <><div><dt>CPU</dt><dd><Meter value={m.cpu} label="CPU" /></dd></div>
                <div><dt>Memory</dt><dd><Meter value={m.mem} label="Memory" /></dd></div>
                <div><dt>Disk</dt><dd><Meter value={m.disk} label="Disk" /></dd></div>
                <div><dt>Load average</dt><dd className="num">{m.load1.toFixed(2)}<small> on {m.cores} cores</small></dd></div>
                <div><dt>Network in / out</dt><dd className="num">{bits(m.rx)} / {bits(m.tx)}</dd></div></>}
              <div><dt>ASR, last hour</dt><dd className="num">{pct(n.hour.asr)}</dd></div>
              <div><dt>ACD, last hour</dt><dd className="num">{n.hour.acd === null ? 'n/a' : duration(n.hour.acd)}</dd></div>
            </dl>
            <div className="actions">
              {m && <button type="button" aria-expanded={open === n.id} onClick={() => setOpen(open === n.id ? 0 : n.id)}>{open === n.id ? 'Hide history' : 'Show history'}</button>}
              {admin && !isDemo && <><button type="button" onClick={() => setEdit(n)}>Edit</button><button type="button" onClick={() => setInstall({ node: n, key: '', freepbx: n.platform === 'freepbx' })}>Connection steps</button></>}
            </div>
            {admin && !isDemo && n.status === 'ok' && n.last_sip === 0 && <p className="note"><Status tone="warn">The agent is connected, but no SIP has arrived from Asterisk yet. If there are calls, run sudo ./install.sh check on that server.</Status></p>}
            {admin && n.queue_error && <p className="note"><Status tone="warn">Queues cannot be read: {n.queue_error}. Run sudo ./install.sh check on that server.</Status></p>}
            {open === n.id && <History id={n.id} />}
          </section>)
      })}
      {edit && <Edit node={edit === 'new' ? null : edit} onClose={() => setEdit(null)} onSaved={(node, key, freepbx) => { reloadNodes(); setEdit(null); if (key) setInstall({ node, key, freepbx }) }} />}
      {install && <Install node={install.node} first={install.key} freepbx={install.freepbx} onClose={() => { setInstall(null); reloadNodes() }} />}
    </>
  )
}

function History({ id }: { id: number }) {
  const [range, setRange] = useState('360')
  const { data, error } = useApi<{ step: number; points: Metrics[] }>(`/nodes/${id}/metrics` + query({ range }), 30000)
  const p = data?.points ?? []
  const chart = (title: string, f: (m: Metrics) => number, fmt: (v: number) => string, max?: number) => (
    <Panel title={title}><TimeChart label={title} kind="line" height={150} ts={p.map((x) => x.ts)} step={data?.step ?? 60000} max={max} format={fmt} series={[{ name: title, color: 'var(--in)', values: p.map(f) }]} /></Panel>)
  return (
    <div className="history">
      <Seg label="Period" value={range} onChange={setRange} options={[['60', '1 hour'], ['360', '6 hours'], ['1440', '24 hours'], ...(isDemo ? [] : [['10080', '7 days'] as [string, string]])]} />
      <Problem>{error}</Problem>
      <div className="three">{chart('CPU', (m) => m.cpu, (v) => Math.round(v) + '%', 100)}{chart('Memory', (m) => m.mem, (v) => Math.round(v) + '%', 100)}{chart('Network in', (m) => m.rx, (v) => bits(v).replace('bit/s', ''))}</div>
    </div>
  )
}

function Edit({ node, onClose, onSaved }: { node: Node | null; onClose: () => void; onSaved: (n: Node | null, key: string, freepbx: boolean) => void }) {
  const { data: customers } = useApi<Customer[]>('/customers')
  const [peers, setPeers] = useState(node?.peers.length ? node.peers : [{ ip: '', name: '' }])
  const [error, setError] = useState('')
  const save = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const f = Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>
    try {
      const body = { customer_id: +(f.customer_id ?? node?.customer_id ?? customers?.[0]?.id ?? 0), name: f.name, platform: f.platform, sip_ips: f.sip_ips, source_ip: f.source_ip, capture_id: +f.capture_id || 0, max_calls: +f.max_calls || 0 }
      const r = await api<{ id: number; key: string }>(node ? '/nodes/' + node.id : '/nodes', node ? 'PUT' : 'POST', body)
      if (node) await api(`/nodes/${r.id}/peers`, 'PUT', peers.filter((p) => p.ip.trim() || p.name.trim()))
      onSaved(node, r.key, f.platform === 'freepbx')
    } catch (e) { setError((e as Error).message) }
  }
  if (!customers) return null
  return (
    <Dialog title={node ? 'Edit ' + node.name : 'Add a server'} onClose={onClose}>
      <form onSubmit={save}>
        <Field label="Name"><input name="name" defaultValue={node?.name} required autoFocus placeholder="pbx-01" /></Field>
        {!node && customers.length > 1 && <Field label="Company"><select name="customer_id">{customers.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}</select></Field>}
        <Field label="Platform"><select name="platform" defaultValue={node?.platform ?? 'asterisk'}>{Object.entries(platformName).map(([k, v]) => <option key={k} value={k}>{v}</option>)}</select></Field>
        <Field label="Call capacity" hint="The most call legs this server should carry. Used for the load figure. 0 if unknown."><input name="max_calls" type="number" min="0" defaultValue={node?.max_calls ?? 0} /></Field>
        <Field label="The server's own IP addresses" hint="Tells inbound from outbound calls. The agent fills this in. Add the public address too if the server is behind NAT."><input name="sip_ips" defaultValue={node?.sip_ips} placeholder="Leave empty to detect" /></Field>
        {node && <fieldset><legend>Carriers and trunks</legend>
          {peers.map((p, i) => <div className="pair" key={i}>
            <input aria-label="Address" placeholder="203.0.113.10" value={p.ip} onChange={(e) => setPeers(peers.map((x, j) => (j === i ? { ...x, ip: e.target.value } : x)))} />
            <input aria-label="Name" placeholder="Carrier name" value={p.name} onChange={(e) => setPeers(peers.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
            <button type="button" className="ghost" onClick={() => setPeers(peers.filter((_, j) => j !== i))}>Remove</button></div>)}
          <button type="button" onClick={() => setPeers([...peers, { ip: '', name: '' }])}>Add a carrier</button></fieldset>}
        <details><summary>Receive HEP directly, without the agent</summary>
          <p className="dim">Only for servers that send HEP straight to this machine. It is not encrypted, so keep it on a private network.</p>
          <Field label="Accept from this address"><input name="source_ip" defaultValue={node?.source_ip} /></Field>
          <Field label="Capture ID" hint="0 accepts any"><input name="capture_id" type="number" min="0" defaultValue={node?.capture_id ?? 0} /></Field></details>
        <Problem>{error}</Problem>
        <div className="actions"><button className="primary">{node ? 'Save' : 'Add and show the steps'}</button><span className="push" />
          {node && <Confirm label="Remove this server" sure="Remove it with all its calls" onYes={() => api('/nodes/' + node.id, 'DELETE').then(() => onSaved(null, '', false), (e) => setError(e.message))} />}</div>
      </form>
    </Dialog>
  )
}

function Install({ node, first, freepbx, onClose }: { node: Node | null; first: string; freepbx: boolean; onClose: () => void }) {
  const { servers, me } = useApp()
  const [key, setKey] = useState(first)
  const [error, setError] = useState('')
  const [secret] = useState(() => [...crypto.getRandomValues(new Uint8Array(12))].map((b) => b.toString(16).padStart(2, '0')).join(''))
  const url = location.origin
  const cmd = `sudo ./install.sh agent --server ${url} --key ${key || 'YOUR-KEY'}${me.pin ? ' --pin ' + me.pin : ''}${freepbx ? ' --freepbx yes' : ''}`
  const hep = `[general]\nenabled = yes\ncapture_address = 127.0.0.1:9060\ncapture_id = 1\nuuid_type = call-id`
  const ami = `[general]\nenabled = yes\nbindaddr = 127.0.0.1\n\n[trunkline]\nsecret = ${secret}\ndeny = 0.0.0.0/0.0.0.0\npermit = 127.0.0.1/255.255.255.255\nread = agent\nwrite = reporting`
  const Code = ({ text }: { text: string }) => <div className="code"><pre>{text}</pre><Copy text={text} /></div>
  const live = servers.find((s) => s.id === node?.id)
  return (
    <Dialog title={freepbx ? 'Connect a FreePBX server' : 'Connect an Asterisk server'} onClose={onClose}>
      {me.local_only && <p className="note">This Trunkline answers only on its own machine, so these steps work for an Asterisk on that same machine. For one elsewhere, first {me.docker ? <>set <code>TRUNKLINE_LISTEN</code> in the file <code>.env</code> next to <code>compose.yaml</code> to an address the Asterisk server can reach, run <code>docker compose up -d</code></> : <>run <code>sudo ./install.sh server --listen ADDRESS</code> here, with an address the Asterisk server can reach</>}, and open Trunkline at that address.</p>}
      <ol className="steps">
        <li><p>Copy the Trunkline folder to the {freepbx ? 'FreePBX' : 'Asterisk'} server and run this in it. It installs the agent as a service, then lists what is still missing.</p>
          {freepbx && <p>It also writes <code>hep.conf</code> and adds a read-only login to <code>manager_custom.conf</code>. FreePBX leaves both alone when you press Apply Config, and running calls are not interrupted.</p>}
          {key ? <p className="note">The key is shown only now. If you lose it, make a new one here.</p> : node && <p className="note">The key was shown when the server was added. <Confirm label="Make a new key" sure="Replace the key; the old one stops working" onYes={() => api<{ key: string }>(`/nodes/${node.id}/key`, 'POST', {}).then((r) => setKey(r.key), (e) => setError(e.message))} /></p>}
          <Problem>{error}</Problem><Code text={cmd} /></li>
        {!freepbx && <><li><p>Put this in <code>/etc/asterisk/hep.conf</code>. It makes Asterisk hand its PJSIP messages and call quality reports to the agent.</p><Code text={hep} /></li>
        <li><p>Load the modules. Asterisk keeps running and calls are not interrupted.</p><Code text={'sudo asterisk -rx "module load res_hep.so"\nsudo asterisk -rx "module load res_hep_pjsip.so"\nsudo asterisk -rx "module load res_hep_rtcp.so"'} /></li>
        <li><p>For queue figures, add this read-only login to <code>/etc/asterisk/manager.conf</code>. If the file already has a <code>[general]</code> section, change the lines there instead of adding a second one. The secret was made just now and is not stored here.</p><Code text={ami} />
          <p>Then load it and give it to the agent:</p><Code text={`sudo asterisk -rx "manager reload"\nsudo ./install.sh agent --ami-user trunkline --ami-secret ${secret}`} /></li></>}
        <li><p>Check the whole setup. This changes nothing. It also finds settings that would stop Trunkline after the next restart of Asterisk, and says how to fix them.</p><Code text="sudo ./install.sh check" /></li>
      </ol>
      {live && live.status === 'ok' && <Status tone="good">This server is connected.</Status>}
    </Dialog>
  )
}
