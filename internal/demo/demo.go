// Package demo generates believable call center traffic. It produces real SIP
// messages and passes them through the same path as captured ones.
package demo

import (
	"container/heap"
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"net/netip"
	"strings"
	"time"

	"trunkline/internal/agent"
	"trunkline/internal/api"
	"trunkline/internal/engine"
	"trunkline/internal/hep"
	"trunkline/internal/store"
)

type item struct {
	at   time.Time
	node int64
	pkt  *hep.Packet
	fn   func(time.Time)
	seq  int
}
type queue []*item

func (q queue) Len() int { return len(q) }
func (q queue) Less(i, j int) bool {
	return q[i].at.Before(q[j].at) || q[i].at.Equal(q[j].at) && q[i].seq < q[j].seq
}
func (q queue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *queue) Push(x any)   { *q = append(*q, x.(*item)) }
func (q *queue) Pop() any     { o := *q; x := o[len(o)-1]; *q = o[:len(o)-1]; return x }

type carrier struct {
	ip, name          string
	answer            float64 // chance that an outbound attempt is answered
	down              float64 // chance of a 503
	jitter, loss, pdd float64
	weight            float64
	codec             string
}

type site struct {
	customer, name, platform, ip, ua string
	id                               int64
	max, phones                      int
	inRate, outRate                  float64 // calls per second at the peak
	carriers                         []carrier
	cpu, mem, disk                   float64
	did                              []string
	queues                           []string
}

var sites = []*site{
	{customer: "Northwind Support", name: "nw-pbx-01", platform: "asterisk", ip: "10.20.0.10", ua: "Asterisk PBX 20.6.0",
		max: 200, phones: 48, inRate: .085, outRate: .05, cpu: 8, mem: 41, disk: 37, did: []string{"12025550100", "12025550101", "12025550140"}, queues: []string{"support", "billing", "sales"},
		carriers: []carrier{
			{"203.0.113.10", "Carrier A", .62, .01, 4, .1, 1.6, 3, "PCMA"},
			{"198.51.100.24", "Carrier B", .41, .14, 19, 2.1, 3.9, 1.6, "G729"},
		}},
	{customer: "Northwind Support", name: "nw-pbx-02", platform: "asterisk", ip: "10.20.0.11", ua: "Asterisk PBX 20.6.0",
		max: 120, phones: 24, inRate: .035, outRate: .02, cpu: 6, mem: 36, disk: 22, did: []string{"12025550160"}, queues: []string{"tier-2"},
		carriers: []carrier{{"203.0.113.10", "Carrier A", .60, .01, 4, .1, 1.7, 1, "PCMA"}}},
	{customer: "Harbor Travel", name: "harbor-pbx-01", platform: "asterisk", ip: "10.44.8.5", ua: "Asterisk PBX 22.2.0",
		max: 150, phones: 30, inRate: .05, outRate: .04, cpu: 11, mem: 58, disk: 64, did: []string{"13125550110", "13125550118"}, queues: []string{"bookings", "changes"},
		carriers: []carrier{
			{"192.0.2.45", "Carrier C", .57, .02, 6, .2, 2.0, 1, "PCMU"},
		}},
}

type Sim struct {
	e   *engine.Engine
	db  *store.Store
	q   queue
	r   *rand.Rand
	seq int
	n   int

	trouble time.Time
}

// Setup creates the demo customers and servers once.
func Setup(db *store.Store, e *engine.Engine) (*Sim, bool, error) {
	s := &Sim{e: e, db: db, r: rand.New(rand.NewPCG(7, 11))}
	fresh := false
	for _, st := range sites {
		err := db.QueryRow(`SELECT n.id FROM nodes n JOIN customers c ON c.id=n.customer_id WHERE n.name=? AND c.name=?`, st.name, st.customer).Scan(&st.id)
		if err == nil {
			continue
		}
		fresh = true
		now := time.Now().UnixMilli()
		err = db.Tx(func(tx *sql.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO customers(name,created_at) VALUES(?,?)`, st.customer, now); err != nil {
				return err
			}
			res, err := tx.Exec(`INSERT INTO nodes(customer_id,name,platform,key_hash,sip_ips,max_calls,created_at)
				SELECT id,?,?,?,?,?,? FROM customers WHERE name=?`, st.name, st.platform, engine.HashKey(fmt.Sprint("demo", rand.Uint64())), st.ip, st.max, now, st.customer)
			if err != nil {
				return err
			}
			st.id, _ = res.LastInsertId()
			for _, c := range st.carriers {
				if _, err := tx.Exec(`INSERT INTO peers(node_id,ip,name) VALUES(?,?,?)`, st.id, c.ip, c.name); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
	}
	if fresh {
		for _, r := range []string{
			`('asr','<',60,30,20)`, `('ner','<',90,30,20)`, `('mos','<',3.6,15,10)`, `('capacity','>',80,5,0)`, `('cpu','>',85,5,0)`, `('silent','>',5,5,0)`} {
			if _, err := db.Exec(`INSERT INTO alert_rules(metric,op,threshold,window_min,min_calls) VALUES` + r); err != nil {
				return nil, false, err
			}
		}
	}
	return s, fresh, e.Reload()
}

func (s *Sim) push(at time.Time, node int64, p *hep.Packet, fn func(time.Time)) {
	s.seq++
	heap.Push(&s.q, &item{at, node, p, fn, s.seq})
}

// Busy follows a working day, with a dip at lunch and a quiet night.
func busy(t time.Time) float64 {
	h := float64(t.Hour()) + float64(t.Minute())/60
	g := func(c, w float64) float64 { return math.Exp(-(h - c) * (h - c) / (2 * w * w)) }
	return .16 + .84*math.Min(1, g(10.5, 2)+.95*g(15.5, 2.2))
}

// Run fills in history, then goes on in real time until ctx ends.
func (s *Sim) Run(ctx context.Context, history time.Duration, ready func()) error {
	now := time.Now()
	start := now.Add(-history)
	s.trouble = now.Add(-38 * time.Minute)
	for _, st := range sites {
		s.arrivals(st, start, true)
		s.arrivals(st, start, false)
		s.host(st, start)
		for i := range st.phones {
			s.register(st, i, start.Add(time.Duration(s.r.IntN(300))*time.Second))
		}
	}
	tick, tickEvery := start, time.Minute
	n := 0
	for ctx.Err() == nil && s.q.Len() > 0 && s.q[0].at.Before(now) {
		it := heap.Pop(&s.q).(*item)
		for tick.Before(it.at) {
			s.e.Tick(tick)
			tick = tick.Add(tickEvery)
		}
		s.do(it, it.at)
		if n++; n%5000 == 0 {
			if err := s.e.Flush(); err != nil {
				return err
			}
		}
	}
	if err := s.e.Flush(); err != nil {
		return err
	}
	ready()
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-t.C:
			for s.q.Len() > 0 && !s.q[0].at.After(now) {
				s.do(heap.Pop(&s.q).(*item), now)
			}
		}
	}
}

func (s *Sim) do(it *item, wall time.Time) {
	if it.fn != nil {
		it.fn(it.at)
		return
	}
	s.e.Apply(it.node, it.pkt, wall)
}

func (s *Sim) arrivals(st *site, at time.Time, inbound bool) {
	rate := st.outRate
	if inbound {
		rate = st.inRate
	}
	gap := s.r.ExpFloat64() / (rate * busy(at))
	s.push(at.Add(time.Duration(gap*1e9)), 0, nil, func(t time.Time) {
		if inbound {
			s.inbound(st, t)
		} else {
			s.outbound(st, t)
		}
		s.arrivals(st, t, inbound)
	})
}

func (s *Sim) host(st *site, at time.Time) {
	n := 0
	for _, c := range s.e.Active() {
		if c.NodeID == st.id {
			n++
		}
	}
	f := float64(n)
	j := func(a float64) float64 { return (s.r.Float64() - .5) * a }
	cpu := st.cpu + f*.42 + j(5)
	mbps := f*87000 + 40000 + s.r.Float64()*30000
	s.db.Exec(`INSERT OR REPLACE INTO metrics(node_id,ts,cpu,load1,mem,disk,rx,tx,cores,uptime) VALUES(?,?,?,?,?,?,?,?,8,?)`,
		st.id, at.UnixMilli(), cpu, cpu/100*8*.8+s.r.Float64()*.2, st.mem+f*.05+j(1), st.disk, mbps, mbps*(1+j(.06)), int64(41*86400)+at.Unix()%86400)
	step := time.Minute
	if time.Since(at) < 2*time.Minute {
		step = 10 * time.Second
		s.e.TouchAgent(st.id)
		s.queueState(st, at)
	}
	s.push(at.Add(step), 0, nil, func(t time.Time) { s.host(st, t) })
}

// queueState derives queue figures from the calls that are up right now.
func (s *Sim) queueState(st *site, at time.Time) {
	talking := map[string]string{}
	served := map[string]bool{}
	calls := s.e.Active()
	for _, c := range calls {
		if c.NodeID != st.id {
			continue
		}
		if c.Direction == "out" && len(c.ToUser) == 4 {
			talking[c.ToUser] = map[bool]string{true: "talking", false: "ringing"}[c.State == "answered"]
			served[c.RelatedID] = true
		} else if c.Direction == "in" && len(c.FromUser) == 4 {
			talking[c.FromUser] = "talking"
		}
	}
	waits := make([][2]int64, len(st.queues))
	for _, c := range calls {
		if c.NodeID == st.id && c.Direction == "in" && len(c.FromUser) > 4 && c.State == "answered" && !served[c.CallID] {
			i := int(c.Start) % len(st.queues)
			longest := max(0, (at.UnixMilli()-c.Answer)/1000)
			waits[i] = [2]int64{waits[i][0] + 1, max(waits[i][1], longest)}
		}
	}
	var out []agent.Queue
	per := st.phones / len(st.queues)
	day := at.Sub(at.Truncate(24*time.Hour)).Hours() / 24
	for i, name := range st.queues {
		done := int(st.inRate * 86400 * .45 * day / float64(len(st.queues)) * (1.2 - .2*float64(i)))
		q := agent.Queue{Name: name, Waiting: int(waits[i][0]), Longest: int(waits[i][1]), Completed: done, Abandoned: done / (11 + 4*i),
			Hold: 14 + 5*i, Talk: 205 + 30*i, SLTarget: 20, SL: 88.4 - 9.3*float64(i)}
		for k := range per {
			ext, _, _ := s.phone(st, i*per+k)
			state := talking[ext]
			if state == "" {
				state = "ready"
				if k%9 == 4 {
					state = "paused"
				} else if i*per+k == 3 {
					state = "offline" // the phone with the wrong password
				}
			}
			q.Members = append(q.Members, agent.Member{Name: "Agent " + ext, State: state, Taken: done/per + (k*7)%5, LastCall: at.Unix() - int64(k*47%900)})
		}
		out = append(out, q)
	}
	api.SaveQueues(s.db, st.id, at.UnixMilli(), out)
}

// dialog writes one SIP dialog.
type dialog struct {
	s              *Sim
	node           int64
	a, b           netip.AddrPort
	from, to, dom  string
	id, ta, tb, br string
	uaA, uaB       string
	cseq           int
	codec          string
	xcid           string
}

func (s *Sim) hex(n int) string {
	const h = "0123456789abcdef"
	b := make([]byte, n)
	for i := range b {
		b[i] = h[s.r.IntN(16)]
	}
	return string(b)
}

func (s *Sim) dialog(node int64, a, b, from, to, uaA, uaB, codec string) *dialog {
	s.n++
	ap := func(v string) netip.AddrPort {
		if !strings.Contains(v, ":") {
			v += ":5060"
		}
		return netip.MustParseAddrPort(v)
	}
	d := &dialog{s: s, node: node, a: ap(a), b: ap(b), from: from, to: to, uaA: uaA, uaB: uaB, codec: codec,
		ta: s.hex(10), tb: s.hex(10), br: s.hex(12), cseq: 100 + s.r.IntN(900)}
	d.dom = d.b.Addr().String()
	d.id = s.hex(24) + "@" + d.a.Addr().String()
	return d
}

func (d *dialog) sdp(ip netip.Addr) string {
	pt, names := map[string]string{"PCMU": "0", "PCMA": "8", "G729": "18", "opus": "111"}[d.codec], map[string]string{"PCMU": "PCMU/8000", "PCMA": "PCMA/8000", "G729": "G729/8000", "opus": "opus/48000/2"}[d.codec]
	port := 10000 + 2*d.s.r.IntN(5000)
	return fmt.Sprintf("v=0\r\no=- %d 1 IN IP4 %s\r\ns=call\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %s 101\r\na=rtpmap:%s %s\r\na=rtpmap:101 telephone-event/8000\r\na=fmtp:101 0-16\r\na=ptime:20\r\na=sendrecv\r\n",
		100000+d.s.r.IntN(900000), ip, ip, port, pt, pt, names)
}

func (d *dialog) emit(at time.Time, fwd bool, first, method string, tagged bool, extra, body string) {
	src, dst, ua := d.a, d.b, d.uaA
	if !fwd {
		src, dst, ua = d.b, d.a, d.uaB
	}
	req := !strings.HasPrefix(first, "SIP/2.0")
	// Requests carry the sender's Via; responses return the requester's.
	via := src
	if !req {
		via = dst
	}
	from, to := fmt.Sprintf("<sip:%s@%s>;tag=%s", d.from, d.a.Addr(), d.ta), fmt.Sprintf("<sip:%s@%s>", d.to, d.dom)
	if tagged {
		to += ";tag=" + d.tb
	}
	if method == "BYE" && fwd != req { // sent by the called side
		from, to = to, from
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK%s;rport\r\n", first, via, d.br)
	if req {
		b.WriteString("Max-Forwards: 70\r\n")
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\n", from, to, d.id, d.cseq, method)
	user := d.from
	if !fwd {
		user = d.to
	}
	if method == "INVITE" && !strings.Contains(first, " 100 ") {
		fmt.Fprintf(&b, "Contact: <sip:%s@%s>\r\n", user, src)
	}
	fmt.Fprintf(&b, "User-Agent: %s\r\n%s", ua, extra)
	if body != "" {
		b.WriteString("Content-Type: application/sdp\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len(body), body)
	d.s.push(at, d.node, &hep.Packet{Src: src, Dst: dst, Proto: 17, Time: at, Type: hep.TypeSIP, Payload: []byte(b.String())}, nil)
}

func (d *dialog) ms(lo, hi int) time.Duration {
	return time.Duration(lo+d.s.r.IntN(hi-lo+1)) * time.Millisecond
}

func (d *dialog) invite(at time.Time, extra string) time.Time {
	if d.xcid != "" {
		extra += "X-CID: " + d.xcid + "\r\n"
	}
	d.emit(at, true, fmt.Sprintf("INVITE sip:%s@%s SIP/2.0", d.to, d.dom), "INVITE", false,
		"Allow: INVITE, ACK, CANCEL, OPTIONS, BYE, REFER, NOTIFY\r\n"+extra, d.sdp(d.a.Addr()))
	at = at.Add(d.ms(4, 30))
	d.emit(at, false, "SIP/2.0 100 Trying", "INVITE", false, "", "")
	return at
}
func (d *dialog) reply(at time.Time, code int, reason string) {
	body := ""
	if code == 183 || code == 200 {
		body = d.sdp(d.b.Addr())
	}
	d.emit(at, false, fmt.Sprintf("SIP/2.0 %d %s", code, reason), "INVITE", true, "", body)
}
func (d *dialog) ack(at time.Time) {
	d.emit(at, true, fmt.Sprintf("ACK sip:%s@%s SIP/2.0", d.to, d.dom), "ACK", true, "", "")
}
func (d *dialog) fail(at time.Time, code int, reason string) {
	d.reply(at, code, reason)
	d.ack(at.Add(d.ms(3, 25)))
}
func (d *dialog) answer(at time.Time) {
	d.reply(at, 200, "OK")
	d.ack(at.Add(d.ms(5, 40)))
}
func (d *dialog) cancel(at time.Time) {
	d.emit(at, true, fmt.Sprintf("CANCEL sip:%s@%s SIP/2.0", d.to, d.dom), "CANCEL", false, "", "")
	at = at.Add(d.ms(3, 20))
	d.emit(at, false, "SIP/2.0 200 OK", "CANCEL", true, "", "")
	d.fail(at.Add(time.Millisecond), 487, "Request Terminated")
}
func (d *dialog) bye(at time.Time, byCaller bool) {
	d.s.push(at, 0, nil, func(at time.Time) {
		d.cseq, d.br = d.cseq+1, d.s.hex(12)
		user, host := d.to, d.b.Addr()
		if !byCaller {
			user, host = d.from, d.a.Addr()
		}
		d.emit(at, byCaller, fmt.Sprintf("BYE sip:%s@%s SIP/2.0", user, host), "BYE", true, "Reason: Q.850;cause=16;text=\"Normal call clearing\"\r\n", "")
		d.emit(at.Add(d.ms(3, 30)), !byCaller, "SIP/2.0 200 OK", "BYE", true, "", "")
	})
}

// rtcp sends quality reports every few seconds during a call.
func (d *dialog) rtcp(from, to time.Time, jitter, loss float64) {
	jitter *= .6 + d.s.r.Float64()*.9
	loss *= d.s.r.Float64() * 2
	step := max(5*time.Second, to.Sub(from)/24)
	for t := from.Add(step); t.Before(to); t = t.Add(step) {
		j, l := jitter*(.6+d.s.r.Float64()*.8), loss*(.3+d.s.r.Float64()*1.4)
		body := fmt.Sprintf(`{"type":201,"ssrc":%d,"report_blocks":[{"source_ssrc":%d,"fraction_lost":%.0f,"ia_jitter":%.0f}]}`,
			d.s.r.Uint32(), d.s.r.Uint32(), l*2.56, j*8)
		d.s.push(t, d.node, &hep.Packet{Src: d.a, Dst: d.b, Proto: 17, Time: t, Type: hep.TypeRTCP, CorrelationID: d.id, Payload: []byte(body)}, nil)
	}
}

func (s *Sim) carrier(st *site) *carrier {
	var sum float64
	for _, c := range st.carriers {
		sum += c.weight
	}
	x := s.r.Float64() * sum
	for i := range st.carriers {
		if x -= st.carriers[i].weight; x < 0 {
			return &st.carriers[i]
		}
	}
	return &st.carriers[0]
}

func (s *Sim) number() string {
	area := []string{"202", "212", "312", "415", "617", "713"}
	return fmt.Sprintf("1%s55501%02d", area[s.r.IntN(len(area))], s.r.IntN(100))
}

var phoneUA = []string{"Yealink SIP-T46U 108.86.0.45", "Yealink SIP-T54W 96.86.0.70", "Grandstream GRP2614 1.0.11.6", "Zoiper v5.6.4"}

func (s *Sim) phone(st *site, i int) (ext, addr, ua string) {
	net := st.ip[:strings.LastIndex(st.ip, ".")]
	net = net[:strings.LastIndex(net, ".")]
	return fmt.Sprint(2001 + i), fmt.Sprintf("%s.30.%d:5060", net, 20+i), phoneUA[(i*7+int(st.id))%len(phoneUA)]
}

func (s *Sim) talk(mean float64) time.Duration {
	v := math.Exp(s.r.NormFloat64()*.8) * mean * .73
	return time.Duration(math.Min(math.Max(v, 3), 3000) * 1e9)
}

// inbound: customer -> carrier -> server, then server -> agent phone.
func (s *Sim) inbound(st *site, at time.Time) {
	c := s.carrier(st)
	d := s.dialog(st.id, c.ip, st.ip, s.number(), st.did[s.r.IntN(len(st.did))], c.name+" SBC", st.ua, c.codec)
	t := d.invite(at, "")
	if s.r.Float64() < .02 {
		d.fail(t.Add(d.ms(5, 40)), 404, "Not Found")
		return
	}
	d.reply(t.Add(d.ms(20, 90)), 180, "Ringing")
	up := t.Add(d.ms(300, 1200))
	d.answer(up) // the queue answers
	wait := time.Duration(s.r.ExpFloat64()*14e9) + time.Second
	patience := time.Duration(s.r.ExpFloat64()*160e9) + 5*time.Second
	if wait > patience {
		d.rtcp(up, up.Add(patience), c.jitter, c.loss)
		d.bye(up.Add(patience), true)
		return
	}
	ringAt := up.Add(wait)
	for try := range 3 {
		ext, addr, ua := s.phone(st, s.r.IntN(st.phones))
		g := s.dialog(st.id, st.ip, addr, d.from, ext, st.ua, ua, "PCMA")
		g.xcid = d.id
		rt := g.invite(ringAt, "")
		g.reply(rt.Add(g.ms(30, 200)), 180, "Ringing")
		if try < 2 && s.r.Float64() < .13 {
			ringAt = ringAt.Add(15 * time.Second)
			g.cancel(ringAt)
			continue
		}
		ans := rt.Add(g.ms(1500, 7000))
		g.answer(ans)
		end := ans.Add(s.talk(210))
		byCaller := s.r.Float64() < .6
		d.rtcp(up, end, c.jitter, c.loss)
		g.rtcp(ans, end, 2, .03)
		if byCaller {
			d.bye(end, true)
			g.bye(end.Add(g.ms(5, 40)), true)
		} else {
			g.bye(end, false)
			d.bye(end.Add(d.ms(5, 40)), false)
		}
		return
	}
}

// outbound: agent phone -> server (with a login challenge), then -> carrier.
func (s *Sim) outbound(st *site, at time.Time) {
	s.dial(st, at, s.carrier(st), s.r.IntN(st.phones), s.number(), 0)
}

func (s *Sim) dial(st *site, at time.Time, c *carrier, agent int, num string, try int) {
	ext, addr, ua := s.phone(st, agent)
	a := s.dialog(st.id, addr, st.ip, ext, num, ua, st.ua, "PCMA")
	t := a.invite(at, "")
	t = t.Add(a.ms(1, 5))
	a.emit(t, false, "SIP/2.0 407 Proxy Authentication Required", "INVITE", true,
		fmt.Sprintf("Proxy-Authenticate: Digest realm=\"%s\", nonce=\"%s\", algorithm=MD5, qop=\"auth\"\r\n", st.name, s.hex(20)), "")
	t = t.Add(a.ms(10, 40))
	a.ack(t)
	a.cseq, a.br = a.cseq+1, s.hex(12)
	t = a.invite(t.Add(a.ms(2, 10)), fmt.Sprintf("Proxy-Authorization: Digest username=\"%s\", realm=\"%s\", nonce=\"%s\", uri=\"sip:%s@%s\", response=\"%s\"\r\n",
		ext, st.name, s.hex(20), num, st.ip, s.hex(32)))

	b := s.dialog(st.id, st.ip, c.ip, st.did[0], num, st.ua, c.name+" SBC", c.codec)
	b.xcid = a.id
	bt := b.invite(t.Add(b.ms(15, 60)), "")
	x, down := s.r.Float64(), c.down
	if c.name == "Carrier B" && at.After(s.trouble) {
		down = .9 // the incident the demo opens with
	}
	switch {
	case x < down:
		if s.r.Float64() < .25 { // carrier says nothing more
			gaveUp := bt.Add(20 * time.Second)
			b.cancel(gaveUp)
			a.fail(gaveUp.Add(a.ms(5, 20)), 503, "Service Unavailable")
			return
		}
		f := bt.Add(b.ms(200, 1800))
		b.fail(f, 503, "Service Unavailable")
		a.fail(f.Add(a.ms(5, 20)), 503, "Service Unavailable")
		if try < 4 && s.r.Float64() < .75 { // people redial when a call fails
			s.push(f.Add(a.ms(4000, 18000)), 0, nil, func(t time.Time) { s.dial(st, t, c, agent, num, try+1) })
		}
		return
	case x < down+.03:
		f := bt.Add(b.ms(150, 900))
		b.fail(f, 404, "Not Found")
		a.fail(f.Add(a.ms(5, 20)), 404, "Not Found")
		return
	}
	ring := bt.Add(time.Duration((c.pdd*(.6+s.r.Float64()*.8) + .1) * 1e9))
	b.reply(ring, 183, "Session Progress")
	a.reply(ring.Add(a.ms(5, 20)), 180, "Ringing")
	y := s.r.Float64()
	switch {
	case y < c.answer:
		ans := ring.Add(a.ms(3000, 17000))
		b.answer(ans)
		a.answer(ans.Add(a.ms(5, 20)))
		end := ans.Add(s.talk(150))
		b.rtcp(ans, end, c.jitter, c.loss)
		a.rtcp(ans, end, 2, .03)
		byAgent := s.r.Float64() < .5
		if byAgent {
			a.bye(end, true)
			b.bye(end.Add(b.ms(5, 30)), true)
		} else {
			b.bye(end, false)
			a.bye(end.Add(a.ms(5, 30)), false)
		}
	case y < c.answer+(1-c.answer)*.45:
		end := ring.Add(a.ms(9000, 32000))
		a.cancel(end)
		b.cancel(end.Add(b.ms(5, 30)))
	case y < c.answer+(1-c.answer)*.75:
		end := ring.Add(b.ms(400, 2500))
		b.fail(end, 486, "Busy Here")
		a.fail(end.Add(a.ms(5, 30)), 486, "Busy Here")
	default:
		end := ring.Add(b.ms(25000, 40000))
		b.fail(end, 480, "Temporarily Unavailable")
		a.fail(end.Add(a.ms(5, 30)), 480, "Temporarily Unavailable")
	}
}

func (s *Sim) register(st *site, i int, at time.Time) {
	ext, addr, ua := s.phone(st, i)
	d := s.dialog(st.id, addr, st.ip, ext, ext, ua, st.ua, "PCMA")
	contact := fmt.Sprintf("Contact: <sip:%s@%s>;expires=600\r\n", ext, addr)
	d.emit(at, true, "REGISTER sip:"+st.ip+" SIP/2.0", "REGISTER", false, contact, "")
	// One phone per site has a wrong password, for something to find.
	if i == 3 {
		d.emit(at.Add(d.ms(5, 30)), false, "SIP/2.0 403 Forbidden", "REGISTER", true, "", "")
	} else {
		d.emit(at.Add(d.ms(5, 30)), false, "SIP/2.0 200 OK", "REGISTER", true, contact, "")
	}
	next := at.Add(time.Duration(480+s.r.IntN(60)) * time.Second)
	if time.Since(at) > time.Hour { // older registrations leave no trace in the list
		next = at.Add(50 * time.Minute)
	}
	s.push(next, 0, nil, func(t time.Time) { s.register(st, i, t) })
}
