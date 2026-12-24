package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"trunkline/internal/hep"
	"trunkline/internal/packet"
	"trunkline/internal/sip"
	"trunkline/internal/store"
)

type Node struct {
	ID         int64
	CustomerID int64
	Name       string
	Kind       string
	Platform   string
	KeyHash    string
	CaptureID  uint32
	SourceIP   netip.Addr
	MaxCalls   int
	Local      map[netip.Addr]bool
}

// Proxy tells whether this server passes calls on instead of ending them.
func (n *Node) Proxy() bool { return n.Platform == "kamailio" || n.Platform == "opensips" }

type message struct {
	node     int64
	callID   string
	ts       int64
	src, dst string
	proto    byte
	raw      string
}

type batch struct {
	calls map[key]Call
	msgs  []message
	regs  map[key]Reg
	qual  []Quality
}

func newBatch() *batch { return &batch{calls: map[key]Call{}, regs: map[key]Reg{}} }

type event struct {
	node *Node
	pkt  *hep.Packet
}

// Stats counts what the listener did since start.
type Stats struct {
	Received, Rejected, Dropped, Bad atomic.Int64
}

type Engine struct {
	DB        *store.Store
	KeepAuth  bool
	Stats     Stats
	events    chan event
	mu        sync.Mutex // guards cor and pending
	cor       *Correlator
	pending   *batch
	nodesMu   sync.RWMutex
	nodes     map[int64]*Node
	byKey     map[string]*Node
	lastSIP   map[int64]int64
	lastAgent map[int64]int64
	warned    map[string]time.Time
}

func New(db *store.Store, maxCall time.Duration) (*Engine, error) {
	e := &Engine{DB: db, events: make(chan event, 20000), pending: newBatch(),
		lastSIP: map[int64]int64{}, lastAgent: map[int64]int64{}, warned: map[string]time.Time{}}
	e.cor = NewCorrelator(e.isLocal, maxCall)
	e.cor.Site = site{e}
	if err := e.Reload(); err != nil {
		return nil, err
	}
	return e, e.resume()
}

func HashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

// Reload reads the server list again after an admin changes it.
func (e *Engine) Reload() error {
	rows, err := store.All(e.DB, func(r *sql.Rows, n *Node) error {
		var src, ips string
		if err := r.Scan(&n.ID, &n.CustomerID, &n.Name, &n.Kind, &n.Platform, &n.KeyHash, &n.CaptureID, &src, &ips, &n.MaxCalls); err != nil {
			return err
		}
		n.SourceIP, _ = netip.ParseAddr(src)
		n.Local = map[netip.Addr]bool{}
		for _, s := range strings.FieldsFunc(ips, func(r rune) bool { return r == ',' || r == ' ' }) {
			if a, err := netip.ParseAddr(s); err == nil {
				n.Local[a.Unmap()] = true
			}
		}
		return nil
	}, `SELECT id, customer_id, name, kind, platform, key_hash, capture_id, source_ip, sip_ips, max_calls FROM nodes`)
	if err != nil {
		return err
	}
	nodes, keys := map[int64]*Node{}, map[string]*Node{}
	for i := range rows {
		n := &rows[i]
		nodes[n.ID] = n
		if n.Kind == "server" {
			keys[n.KeyHash] = n
		}
	}
	e.nodesMu.Lock()
	e.nodes, e.byKey = nodes, keys
	e.nodesMu.Unlock()

	e.mu.Lock()
	for k := range e.cor.Calls {
		if nodes[k.node] == nil {
			delete(e.cor.Calls, k)
		}
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) isLocal(id int64, ip netip.Addr) bool {
	e.nodesMu.RLock()
	defer e.nodesMu.RUnlock()
	n := e.nodes[id]
	return n != nil && n.Local[ip]
}

// AddLocal records an address that belongs to the server itself, which is how
// inbound and outbound calls are told apart.
func (e *Engine) AddLocal(id int64, ips []netip.Addr) {
	e.nodesMu.RLock()
	n := e.nodes[id]
	var all []string
	added := false
	if n != nil {
		have := map[netip.Addr]bool{}
		for ip := range n.Local {
			have[ip] = true
			all = append(all, ip.String())
		}
		for _, ip := range ips {
			ip = ip.Unmap()
			if !have[ip] && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && ip.IsValid() && len(all) < 32 {
				have[ip], added = true, true
				all = append(all, ip.String())
			}
		}
	}
	e.nodesMu.RUnlock()
	if added {
		if _, err := e.DB.Exec(`UPDATE nodes SET sip_ips=? WHERE id=?`, strings.Join(all, ", "), id); err == nil {
			e.Reload()
		}
	}
}

// NodeByKey authenticates an agent.
func (e *Engine) NodeByKey(k string) *Node {
	if k == "" {
		return nil
	}
	e.nodesMu.RLock()
	defer e.nodesMu.RUnlock()
	return e.byKey[HashKey(k)]
}

func (e *Engine) Nodes() map[int64]*Node {
	e.nodesMu.RLock()
	defer e.nodesMu.RUnlock()
	return e.nodes // replaced as a whole by Reload, never changed in place
}

// identify maps a HEP packet to a server: by its key, or for platforms that
// cannot send one, by a source address the admin approved.
func (e *Engine) identify(p *hep.Packet, from netip.Addr) *Node {
	if p.Key != "" {
		return e.NodeByKey(p.Key)
	}
	e.nodesMu.RLock()
	defer e.nodesMu.RUnlock()
	for _, n := range e.nodes {
		if n.Kind == "server" && n.SourceIP.IsValid() && n.SourceIP == from && (n.CaptureID == 0 || n.CaptureID == p.CaptureID) {
			return n
		}
	}
	return nil
}

// Ingest queues one raw HEP packet.
func (e *Engine) Ingest(b []byte, from netip.Addr) {
	p, err := hep.Decode(b)
	if err != nil {
		e.Stats.Bad.Add(1)
		return
	}
	n := e.identify(p, from.Unmap())
	if n == nil {
		e.Stats.Rejected.Add(1)
		e.warnRejected(from.String(), p.CaptureID)
		return
	}
	select {
	case e.events <- event{n, p}:
		e.Stats.Received.Add(1)
	default:
		e.Stats.Dropped.Add(1)
	}
}

// ErrBusy asks the agent to send the batch again later.
var ErrBusy = errors.New("engine: queue is full")

// IngestBatch queues HEP packets from an agent that already proved which
// server it is. It takes the whole batch or nothing.
func (e *Engine) IngestBatch(n *Node, b []byte) error {
	var ps []*hep.Packet
	for len(b) >= 6 {
		l := int(binary.BigEndian.Uint16(b[4:]))
		if string(b[:4]) != "HEP3" || l < 6 || l > len(b) {
			return hep.ErrFormat
		}
		if p, err := hep.Decode(b[:l]); err == nil {
			ps = append(ps, p)
		} else {
			e.Stats.Bad.Add(1)
		}
		b = b[l:]
	}
	if len(e.events)+len(ps) > cap(e.events) {
		return ErrBusy
	}
	for _, p := range ps {
		select {
		case e.events <- event{n, p}:
			e.Stats.Received.Add(1)
		default:
			e.Stats.Dropped.Add(1)
		}
	}
	return nil
}

func (e *Engine) warnRejected(from string, id uint32) {
	e.nodesMu.Lock()
	defer e.nodesMu.Unlock()
	if time.Since(e.warned[from]) < 10*time.Minute || len(e.warned) > 1000 {
		return
	}
	e.warned[from] = time.Now()
	slog.Warn("ignored capture data from an unknown server", "from", from, "capture_id", id)
}

// Listen accepts HEP over UDP and TCP on the same port.
func (e *Engine) Listen(ctx context.Context, addr string) error {
	uc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	if c, ok := uc.(*net.UDPConn); ok {
		c.SetReadBuffer(8 << 20)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		uc.Close()
		return err
	}
	go func() { <-ctx.Done(); uc.Close(); ln.Close() }()
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := uc.ReadFrom(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			e.Ingest(buf[:n], addrOf(from))
		}
	}()
	go func() {
		slots := make(chan struct{}, 512)
		for {
			c, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				c.Close()
				continue
			}
			go func() {
				defer func() { c.Close(); <-slots }()
				for {
					c.SetReadDeadline(time.Now().Add(10 * time.Minute))
					b, err := hep.ReadFrame(c)
					if err != nil {
						if !errors.Is(err, io.EOF) && errors.Is(err, hep.ErrFormat) {
							e.Stats.Bad.Add(1)
						}
						return
					}
					e.Ingest(b, addrOf(c.RemoteAddr()))
				}
			}()
		}
	}()
	return nil
}

func addrOf(a net.Addr) netip.Addr {
	ap, _ := netip.ParseAddrPort(a.String())
	return ap.Addr().Unmap()
}

// Run processes events until ctx ends, then flushes.
func (e *Engine) Run(ctx context.Context) {
	go func() {
		if err := e.rescore(ctx); err != nil {
			slog.Error("updating voice quality of older calls", "err", err)
		}
	}()
	flush := time.NewTicker(250 * time.Millisecond)
	sweep := time.NewTicker(2 * time.Second)
	sample := time.NewTicker(10 * time.Second)
	defer flush.Stop()
	defer sweep.Stop()
	defer sample.Stop()
	for {
		select {
		case ev := <-e.events:
			e.Apply(ev.node.ID, ev.pkt, time.Now())
		case <-flush.C:
			if err := e.Flush(); err != nil {
				slog.Error("saving captured data", "err", err)
			}
		case t := <-sweep.C:
			e.mu.Lock()
			for _, c := range e.cor.Sweep(t) {
				e.pending.calls[key{c.NodeID, c.CallID}] = *c
			}
			e.mu.Unlock()
		case t := <-sample.C:
			e.sample(t)
		case <-ctx.Done():
			for {
				select {
				case ev := <-e.events:
					e.Apply(ev.node.ID, ev.pkt, time.Now())
					continue
				default:
				}
				break
			}
			if err := e.Flush(); err != nil {
				slog.Error("saving captured data", "err", err)
			}
			return
		}
	}
}

// Apply processes one packet. wall is the time it arrived.
func (e *Engine) Apply(node int64, p *hep.Packet, wall time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lastSIP[node] = wall.UnixMilli()
	apply(e.cor, e.pending, node, p, wall, e.KeepAuth)
}

func apply(cor *Correlator, b *batch, node int64, p *hep.Packet, wall time.Time, keepAuth bool) {
	switch p.Type {
	case hep.TypeSIP:
		m := sip.Parse(p.Payload)
		if m == nil {
			return
		}
		call, reg := cor.SIP(node, m, p.Time, wall, p.Src, p.Dst)
		if call != nil {
			b.calls[key{node, call.CallID}] = *call
		}
		if reg != nil {
			b.regs[key{node, reg.AOR}] = *reg
		}
		if m.Method == "OPTIONS" {
			return // keep-alive pings would drown everything else
		}
		raw := m.Raw
		if !keepAuth {
			raw = sip.Redact(raw)
		}
		b.msgs = append(b.msgs, message{node, m.CallID, p.Time.UnixMicro(), p.Src.String(), p.Dst.String(), p.Proto, strings.ToValidUTF8(raw, "\uFFFD")})
	case hep.TypeRTCP:
		call, q := cor.RTCP(node, p.CorrelationID, p.Payload, p.Time, wall, p.Src, p.Dst)
		if call != nil {
			b.calls[key{node, call.CallID}] = *call
			b.qual = append(b.qual, *q)
			for _, t := range cor.share(call) {
				b.calls[key{t.NodeID, t.CallID}] = *t
			}
		}
	}
}

// Flush writes pending changes in one transaction.
func (e *Engine) Flush() error {
	e.mu.Lock()
	b := e.pending
	if len(b.calls) == 0 && len(b.msgs) == 0 && len(b.regs) == 0 && len(b.qual) == 0 {
		e.mu.Unlock()
		return nil
	}
	e.pending = newBatch()
	e.mu.Unlock()
	nodes := e.Nodes()
	return save(e.DB, b, func(id int64) bool { return nodes[id] != nil }, e.countOnce)
}

func save(db *store.Store, b *batch, known func(int64) bool, after func(*sql.Tx, *batch) error) error {
	return db.Tx(func(tx *sql.Tx) error {
		cs, err := tx.Prepare(`INSERT INTO calls(node_id,call_id,from_user,from_host,to_user,to_host,src,dst,peer_ip,direction,
			start,ring,answer,end,state,result,code,reason,ended_by,codec,user_agent,related_id,mos,jitter,loss,reports)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(node_id,call_id) DO UPDATE SET direction=excluded.direction, peer_ip=excluded.peer_ip,
			ring=excluded.ring, answer=excluded.answer, end=excluded.end,
			state=excluded.state, result=excluded.result, code=excluded.code, reason=excluded.reason, ended_by=excluded.ended_by,
			codec=excluded.codec, mos=excluded.mos, jitter=excluded.jitter, loss=excluded.loss, reports=excluded.reports`)
		if err != nil {
			return err
		}
		defer cs.Close()
		for _, c := range b.calls {
			if !known(c.NodeID) {
				continue
			}
			if _, err := cs.Exec(c.NodeID, c.CallID, c.FromUser, c.FromHost, c.ToUser, c.ToHost, c.Src, c.Dst, c.PeerIP, c.Direction,
				c.Start, c.Ring, c.Answer, c.End, c.State, c.Result, c.Code, c.Reason, c.EndedBy, c.Codec, c.UserAgent, c.RelatedID,
				c.MOS, c.Jitter, c.Loss, c.Reports); err != nil {
				return err
			}
		}
		ms, err := tx.Prepare(`INSERT INTO messages(node_id,call_id,ts,src,dst,proto,raw) VALUES(?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer ms.Close()
		for _, m := range b.msgs {
			if !known(m.node) {
				continue
			}
			if _, err := ms.Exec(m.node, m.callID, m.ts, m.src, m.dst, m.proto, m.raw); err != nil {
				return err
			}
		}
		for _, q := range b.qual {
			if !known(q.NodeID) {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO quality(node_id,call_id,ts,src,dst,jitter,loss,mos) VALUES(?,?,?,?,?,?,?,?)`,
				q.NodeID, q.CallID, q.TS, q.Src, q.Dst, q.Jitter, q.Loss, q.MOS); err != nil {
				return err
			}
		}
		for _, r := range b.regs {
			if !known(r.NodeID) {
				continue
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO regs(node_id,aor,contact,user_agent,src,ts,expires,code,reason,call_id)
				VALUES(?,?,?,?,?,?,?,?,?,?)`, r.NodeID, r.AOR, r.Contact, r.UserAgent, r.Src, r.TS, r.Expires, r.Code, r.Reason, r.CallID); err != nil {
				return err
			}
		}
		if after != nil {
			return after(tx, b)
		}
		return nil
	})
}

const callCols = `id,node_id,call_id,from_user,from_host,to_user,to_host,src,dst,peer_ip,direction,start,ring,answer,end,
	state,result,code,reason,ended_by,codec,user_agent,related_id,mos,jitter,loss,reports`

// CallCols lists the columns ScanCall expects.
const CallCols = callCols

func ScanCall(r *sql.Rows, c *Call) error {
	return r.Scan(&c.ID, &c.NodeID, &c.CallID, &c.FromUser, &c.FromHost, &c.ToUser, &c.ToHost, &c.Src, &c.Dst, &c.PeerIP,
		&c.Direction, &c.Start, &c.Ring, &c.Answer, &c.End, &c.State, &c.Result, &c.Code, &c.Reason, &c.EndedBy, &c.Codec,
		&c.UserAgent, &c.RelatedID, &c.MOS, &c.Jitter, &c.Loss, &c.Reports)
}

// resume picks up the calls that were open when the server last stopped.
func (e *Engine) resume() error {
	open, err := store.All(e.DB, ScanCall, `SELECT `+callCols+` FROM calls WHERE state <> 'ended'`)
	if err != nil {
		return err
	}
	now := time.Now()
	for i := range open {
		c := &open[i]
		var raw string
		e.DB.QueryRow(`SELECT raw FROM messages WHERE node_id=? AND call_id=? ORDER BY ts LIMIT 1`, c.NodeID, c.CallID).Scan(&raw)
		if m := sip.Parse([]byte(raw)); m != nil {
			c.fromTag, c.inviteSeq = m.From.Tag, m.CSeq
		}
		ap, _ := netip.ParseAddrPort(c.Src)
		c.from = e.cor.Site.Place(c.NodeID, ap.Addr())
		c.srcIP, c.srcs, c.seen = ap.Addr(), map[netip.Addr]bool{ap.Addr(): true}, now
		c.jSum, c.lSum = c.Jitter*float64(c.Reports), c.Loss*float64(c.Reports)
		e.cor.Calls[key{c.NodeID, c.CallID}] = c
	}
	return nil
}

// rescore brings finished calls from version 1, which scored every codec like
// G.711, onto the current formula. It works in small steps beside live capture.
func (e *Engine) rescore(ctx context.Context) error {
	var v int
	if err := e.DB.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v >= 2 {
		return err
	}
	type row struct {
		id           int64
		codec        string
		jitter, loss float64
	}
	for last := int64(0); ctx.Err() == nil; {
		l, err := store.All(e.DB, func(r *sql.Rows, x *row) error { return r.Scan(&x.id, &x.codec, &x.jitter, &x.loss) },
			`SELECT id, codec, jitter, loss FROM calls WHERE id>? AND reports>0 AND state='ended' ORDER BY id LIMIT 1000`, last)
		if err != nil {
			return err
		}
		if len(l) == 0 {
			_, err := e.DB.Exec(`PRAGMA user_version=2`)
			return err
		}
		if err := e.DB.Tx(func(tx *sql.Tx) error {
			for _, x := range l {
				if _, err := tx.Exec(`UPDATE calls SET mos=? WHERE id=?`, MOS(x.codec, x.jitter, x.loss), x.id); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		last = l[len(l)-1].id
	}
	return nil
}

// Active returns a copy of the calls in progress.
func (e *Engine) Active() []Call {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []Call{}
	for _, c := range e.cor.Calls {
		if c.State != "ended" {
			x := *c
			x.Dup = e.cor.dup(c)
			out = append(out, x)
		}
	}
	return out
}

func (e *Engine) TouchAgent(node int64) {
	e.mu.Lock()
	e.lastAgent[node] = time.Now().UnixMilli()
	e.mu.Unlock()
}

// Seen returns when a server last sent capture data and host metrics.
func (e *Engine) Seen(node int64) (sipAt, agentAt int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastSIP[node], e.lastAgent[node]
}

func (e *Engine) sample(t time.Time) {
	type cnt struct{ in, out, other int }
	m, dup := map[int64]*cnt{}, map[int64]*cnt{}
	for id, n := range e.Nodes() {
		if n.Kind == "server" {
			m[id], dup[id] = &cnt{}, &cnt{}
		}
	}
	for _, c := range e.Active() {
		n := m[c.NodeID]
		if n == nil {
			continue
		}
		for _, n := range []*cnt{n, dup[c.NodeID]} {
			switch c.Direction {
			case "in":
				n.in++
			case "out":
				n.out++
			default:
				n.other++
			}
			if !c.Dup {
				break
			}
		}
	}
	ts := t.UnixMilli() / 10000 * 10000
	err := e.DB.Tx(func(tx *sql.Tx) error {
		for id, n := range m {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO samples VALUES(?,?,?,?,?)`, id, ts, n.in, n.out, n.other); err != nil {
				return err
			}
			if d := dup[id]; *d != (cnt{}) {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO samples_dup VALUES(?,?,?,?,?)`, id, ts, d.in, d.out, d.other); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("saving call counts", "err", err)
	}
}

// Import reads a capture file into its own node, apart from live traffic.
func (e *Engine) Import(node int64, r io.Reader) (calls, msgs int, err error) {
	cor := NewCorrelator(func(int64, netip.Addr) bool { return false }, 24*time.Hour)
	b := newBatch()
	var last time.Time
	dec := packet.NewDecoder(func(p packet.Payload) {
		last = p.Time
		apply(cor, b, node, &hep.Packet{Src: p.Src, Dst: p.Dst, Proto: p.Proto, Time: p.Time, Type: hep.TypeSIP, Payload: p.Data}, p.Time, e.KeepAuth)
	})
	if err := packet.ReadPcap(r, dec.Frame); err != nil {
		return 0, 0, err
	}
	cor.Finish(last)
	for k, c := range cor.Calls {
		b.calls[k] = *c
	}
	err = save(e.DB, b, func(int64) bool { return true }, nil)
	return len(b.calls), len(b.msgs), err
}

// Tick runs the periodic work at a chosen time, for generated history.
func (e *Engine) Tick(t time.Time) {
	e.mu.Lock()
	for _, c := range e.cor.Sweep(t) {
		e.pending.calls[key{c.NodeID, c.CallID}] = *c
	}
	e.mu.Unlock()
	e.sample(t)
}
