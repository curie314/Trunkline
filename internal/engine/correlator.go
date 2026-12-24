// Package engine follows calls and registrations from captured SIP.
package engine

import (
	"encoding/json"
	"math"
	"net/netip"
	"strings"
	"time"

	"trunkline/internal/sip"
)

// Call is one SIP dialog: a single leg between the server and a peer.
type Call struct {
	ID        int64   `json:"id"`
	NodeID    int64   `json:"node_id"`
	CallID    string  `json:"call_id"`
	FromUser  string  `json:"from_user"`
	FromHost  string  `json:"from_host"`
	ToUser    string  `json:"to_user"`
	ToHost    string  `json:"to_host"`
	Src       string  `json:"src"`
	Dst       string  `json:"dst"`
	PeerIP    string  `json:"peer_ip"`
	Direction string  `json:"direction"` // in, out or other, as seen by the server
	Start     int64   `json:"start"`     // Unix milliseconds; 0 means it never happened
	Ring      int64   `json:"ring"`
	Answer    int64   `json:"answer"`
	End       int64   `json:"end"`
	State     string  `json:"state"`  // setup, ringing, answered, ended
	Result    string  `json:"result"` // set once ended
	Code      int     `json:"code"`
	Reason    string  `json:"reason"`
	EndedBy   string  `json:"ended_by"` // caller or callee
	Codec     string  `json:"codec"`
	UserAgent string  `json:"user_agent"`
	RelatedID string  `json:"related_id"`
	MOS       float64 `json:"mos"`
	Jitter    float64 `json:"jitter"`
	Loss      float64 `json:"loss"`
	Reports   int     `json:"reports"`
	Dup       bool    `json:"-"` // a proxy in front recorded the same leg, and that one counts

	fromTag   string
	inviteSeq int
	srcIP     netip.Addr
	from      Place               // where the caller is, for a proxy
	srcs      map[netip.Addr]bool // every hop that sent this INVITE
	canceled  bool
	seen      time.Time // wall clock, for timeouts
	jSum      float64
	lSum      float64
}

type Reg struct {
	NodeID    int64  `json:"node_id"`
	AOR       string `json:"aor"`
	Contact   string `json:"contact"`
	UserAgent string `json:"user_agent"`
	Src       string `json:"src"`
	TS        int64  `json:"ts"`
	Expires   int64  `json:"expires"` // 0 when not registered
	Code      int    `json:"code"`
	Reason    string `json:"reason"`
	CallID    string `json:"call_id"`

	reqExpires int
	seen       time.Time
}

type Quality struct {
	NodeID int64   `json:"-"`
	CallID string  `json:"-"`
	TS     int64   `json:"ts"`
	Src    string  `json:"src"`
	Dst    string  `json:"dst"`
	Jitter float64 `json:"jitter"`
	Loss   float64 `json:"loss"`
	MOS    float64 `json:"mos"`
}

type key struct {
	node int64
	id   string
}

// Limits for how long a call may sit without the signal that would move it on.
const (
	setupTimeout  = 3 * time.Minute
	authTimeout   = 10 * time.Second
	cancelTimeout = 35 * time.Second
	lingerEnded   = 40 * time.Second
)

// Correlator holds the calls in progress. It is not safe for concurrent use.
type Correlator struct {
	Calls   map[key]*Call
	regs    map[key]*Reg
	MaxCall time.Duration // answered calls with no BYE are closed after this
	Local   func(node int64, ip netip.Addr) bool

	// Site describes the servers that belong together. Nil when there is only one.
	Site Site
}

// Place is where an address belongs, as seen from one server.
type Place int

const (
	Outside Place = iota // a carrier, a phone, or a server that is not connected
	PBX                  // another connected server that ends calls, such as Asterisk
	Proxy                // another connected proxy
)

// Site knows how the connected servers of one company relate. A proxy such as
// Kamailio passes a call on under the same Call-ID, so it is recorded there
// and on the server behind it.
type Site interface {
	IsProxy(node int64) bool
	Place(node int64, ip netip.Addr) Place
	Proxies(node int64) []int64 // the other proxies of the same company
}

func NewCorrelator(local func(int64, netip.Addr) bool, maxCall time.Duration) *Correlator {
	return &Correlator{Calls: map[key]*Call{}, regs: map[key]*Reg{}, Local: local, MaxCall: maxCall}
}

// SIP applies one message. It returns the call or registration it changed.
func (c *Correlator) SIP(node int64, m *sip.Msg, ts, wall time.Time, src, dst netip.AddrPort) (*Call, *Reg) {
	if m.Method == "REGISTER" {
		return nil, c.register(node, m, ts, wall, src)
	}
	k, ms := key{node, m.CallID}, ts.UnixMilli()
	call := c.Calls[k]

	if m.Request && m.Method == "INVITE" && m.To.Tag == "" {
		if call == nil {
			call = &Call{
				NodeID: node, CallID: m.CallID,
				FromUser: m.From.User, FromHost: m.From.Host,
				ToUser: m.To.User, ToHost: m.To.Host,
				Src: src.String(), Dst: dst.String(), Start: ms, State: "setup",
				UserAgent: m.UserAgent, RelatedID: m.RelatedID,
				fromTag: m.From.Tag, inviteSeq: m.CSeq, srcIP: src.Addr(),
				srcs: map[netip.Addr]bool{}, seen: wall,
			}
			if u, _ := sip.SplitURI(m.URI); u != "" && call.ToUser == "" {
				call.ToUser = u
			}
			c.direct(call, src, dst)
			c.Calls[k] = call
		} else if call.State == "ended" && m.CSeq > call.inviteSeq && call.Answer == 0 && src.Addr() == call.srcIP {
			// Retried with credentials, or after a redirect.
			call.State, call.Result, call.End, call.Code, call.Reason = "setup", "", 0, 0, ""
		}
		if m.CSeq > call.inviteSeq && (call.Code == 401 || call.Code == 407) {
			call.Code, call.Reason = 0, "" // credentials sent, so the challenge is settled
		}
		call.inviteSeq = max(call.inviteSeq, m.CSeq)
		if len(call.srcs) < 16 {
			call.srcs[src.Addr()] = true
		}
		c.forwarded(call, src, dst)
		call.seen = wall
		c.codec(call, m)
		return call, nil
	}
	if call == nil {
		return nil, nil
	}
	call.seen = wall
	if call.State == "ended" {
		return nil, nil
	}

	switch {
	case m.Request && m.Method == "CANCEL":
		call.canceled = true
	case m.Method == "BYE" && (m.Request || m.Code >= 200 && m.Code < 300):
		// Over TCP, Asterisk now and then leaves a BYE out of its copy. Its answer still ends the call.
		if call.Answer == 0 {
			// The 200 was never captured. The call existed, but not measurably.
			c.end(call, ms, "failed")
			break
		}
		call.EndedBy = "callee"
		if m.From.Tag == call.fromTag {
			call.EndedBy = "caller"
		}
		c.end(call, ms, "completed")
	case !m.Request && m.Method == "INVITE" && call.Answer == 0:
		c.response(call, m, ms, dst)
	default:
		return nil, nil
	}
	return call, nil
}

func (c *Correlator) response(call *Call, m *sip.Msg, ms int64, dst netip.AddrPort) {
	switch {
	case m.Code == 100:
	case m.Code < 200:
		if call.Ring == 0 {
			call.Ring = ms
		}
		call.State, call.Code, call.Reason = "ringing", m.Code, m.Reason
		c.codec(call, m)
	case m.Code < 300:
		if call.Ring == 0 {
			call.Ring = ms
		}
		call.Answer, call.State, call.Code, call.Reason = ms, "answered", m.Code, m.Reason
		c.codec(call, m)
	default:
		// Behind a proxy the same Call-ID crosses several hops. Only the answer
		// to the first hop decides: a proxy may still try another route.
		if (len(call.srcs) > 1 || c.proxy(call.NodeID)) && dst.Addr() != call.srcIP {
			return
		}
		if (m.Code == 401 || m.Code == 407) && !call.canceled {
			call.Code, call.Reason = m.Code, m.Reason // usually retried at once
			return
		}
		call.Code, call.Reason = m.Code, m.Reason
		c.end(call, ms, resultFor(m.Code, call.canceled))
	}
}

func resultFor(code int, canceled bool) string {
	switch {
	case code == 487 || canceled:
		return "canceled"
	case code == 486 || code == 600:
		return "busy"
	case code == 408 || code == 480:
		return "noanswer"
	case code == 403 || code == 603 || code == 401 || code == 407 || code == 607:
		return "rejected"
	}
	return "failed"
}

func (c *Correlator) end(call *Call, ms int64, result string) {
	call.State, call.End, call.Result = "ended", max(ms, call.Start), result
}

func (c *Correlator) codec(call *Call, m *sip.Msg) {
	if s := m.SDP(); s != nil && len(s.Codecs) > 0 {
		call.Codec = s.Codecs[0]
	}
}

func (c *Correlator) proxy(node int64) bool { return c.Site != nil && c.Site.IsProxy(node) }

func (c *Correlator) direct(call *Call, src, dst netip.AddrPort) {
	if c.proxy(call.NodeID) {
		// Everything enters a proxy. What counts is on which side the caller is.
		call.from = c.Site.Place(call.NodeID, src.Addr())
		call.Direction, call.PeerIP = "in", src.Addr().String()
		if call.from == PBX {
			call.Direction = "out"
		}
		return
	}
	from, to := c.Local(call.NodeID, src.Addr()), c.Local(call.NodeID, dst.Addr())
	switch {
	case to && !from:
		call.Direction, call.PeerIP = "in", src.Addr().String()
	case from && !to:
		call.Direction, call.PeerIP = "out", dst.Addr().String()
	default:
		call.Direction, call.PeerIP = "other", dst.Addr().String()
	}
}

// forwarded notes where a proxy sent an outbound call. The last try counts,
// because that is the one that was answered or gave the final error.
func (c *Correlator) forwarded(call *Call, src, dst netip.AddrPort) {
	if !c.proxy(call.NodeID) || call.from == Outside || !c.Local(call.NodeID, src.Addr()) || c.Local(call.NodeID, dst.Addr()) {
		return
	}
	switch to := c.Site.Place(call.NodeID, dst.Addr()); {
	case call.from == PBX && to == PBX:
		call.Direction, call.PeerIP = "other", dst.Addr().String()
	case call.from == PBX || to == Outside:
		call.Direction, call.PeerIP = "out", dst.Addr().String()
	}
}

func (c *Correlator) register(node int64, m *sip.Msg, ts, wall time.Time, src netip.AddrPort) *Reg {
	aor := m.To.User + "@" + m.To.Host
	k := key{node, aor}
	r := c.regs[k]
	if m.Request {
		if c.proxy(node) && c.Local(node, src.Addr()) {
			return nil // passed on to another registrar; the phone is the earlier hop
		}
		if r == nil {
			r = &Reg{NodeID: node, AOR: aor}
			c.regs[k] = r
		}
		r.Contact, r.UserAgent, r.Src, r.CallID, r.seen = m.Contact, m.UserAgent, src.String(), m.CallID, wall
		r.reqExpires = m.Expires
		return nil
	}
	if r == nil || r.CallID != m.CallID || m.Code < 200 || m.Code == 401 || m.Code == 407 {
		// A challenge that is never answered shows up as a stale registration.
		return nil
	}
	r.TS, r.Code, r.Reason = ts.UnixMilli(), m.Code, m.Reason
	if m.Code < 300 {
		exp := m.Expires
		if exp < 0 {
			exp = r.reqExpires
		}
		if exp < 0 {
			exp = 3600
		}
		if r.reqExpires == 0 {
			exp = 0
		}
		r.Expires = 0
		if exp > 0 {
			r.Expires = r.TS + int64(exp)*1000
		}
	}
	return r
}

type rtcpReport struct {
	Blocks []struct {
		Fraction float64 `json:"fraction_lost"`
		Jitter   float64 `json:"ia_jitter"`
	} `json:"report_blocks"`
}

var clockKHz = map[string]float64{"OPUS": 48, "G722": 8}

// RTCP applies a JSON quality report. callID links it to its call.
func (c *Correlator) RTCP(node int64, callID string, payload []byte, ts, wall time.Time, src, dst netip.AddrPort) (*Call, *Quality) {
	call := c.Calls[key{node, callID}]
	if call == nil {
		return nil, nil
	}
	var r rtcpReport
	if json.Unmarshal(payload, &r) != nil || len(r.Blocks) == 0 {
		return nil, nil
	}
	khz := clockKHz[strings.ToUpper(call.Codec)]
	if khz == 0 {
		khz = 8
	}
	var j, l float64
	for _, b := range r.Blocks {
		j, l = max(j, b.Jitter/khz), max(l, b.Fraction/256*100)
	}
	if j < 0 || j > 10000 || l > 100 || l < 0 {
		return nil, nil
	}
	q := &Quality{NodeID: node, CallID: callID, TS: ts.UnixMilli(), Src: src.String(), Dst: dst.String(),
		Jitter: round(j, 2), Loss: round(l, 2), MOS: MOS(call.Codec, j, l)}
	call.Reports++
	call.jSum += j
	call.lSum += l
	n := float64(call.Reports)
	call.Jitter, call.Loss = round(call.jSum/n, 2), round(call.lSum/n, 2)
	call.MOS = MOS(call.Codec, call.Jitter, call.Loss)
	call.seen = wall
	return call, q
}

// share copies the voice quality of a call to the proxies that recorded the
// same leg. A proxy sees no audio itself, and its record is the one that counts.
func (c *Correlator) share(call *Call) (changed []*Call) {
	if c.Site == nil || c.proxy(call.NodeID) {
		return nil
	}
	for _, p := range c.Site.Proxies(call.NodeID) {
		if t := c.Calls[key{p, call.CallID}]; t != nil {
			t.MOS, t.Jitter, t.Loss, t.Reports = call.MOS, call.Jitter, call.Loss, call.Reports
			changed = append(changed, t)
		}
	}
	return changed
}

// dup tells whether another record of the same leg is the one that counts.
func (c *Correlator) dup(call *Call) bool {
	if c.Site == nil {
		return false
	}
	isProxy := c.proxy(call.NodeID)
	for _, p := range c.Site.Proxies(call.NodeID) {
		if (!isProxy || p < call.NodeID) && c.Calls[key{p, call.CallID}] != nil {
			return true
		}
	}
	return false
}

// impairment is what a codec costs before any loss (Ie), and how well it hides
// loss (Bpl, higher is better).
type impairment struct{ ie, bpl float64 }

// From ITU-T G.113 (2007) Amendment 2, tables I.1 and I.3. That table has no
// Bpl for GSM full rate, G.726, G.728 and iLBC, so those use the value of a
// similar codec. G.711 assumes the phone conceals lost packets, as most do.
// Wideband codecs (G.722, Opus) have no value on this narrowband scale and
// count like G.711.
var impairments = map[string]impairment{
	"PCMU": {0, 25.1}, "PCMA": {0, 25.1},
	"G729": {11, 19}, "G723": {15, 16.1}, "GSM": {20, 10}, "GSM-EFR": {5, 10}, "AMR": {5, 10},
	"G726-40": {2, 10}, "G726-32": {7, 10}, "G726-24": {25, 10}, "G726-16": {50, 10}, "G728": {7, 10}, "ILBC": {11, 19},
}

// MOS estimates listening quality from the codec, jitter (ms) and loss (%)
// with a simplified ITU-T G.107 E-model. Network delay is not known from RTCP
// alone, so it is left out.
func MOS(codec string, jitter, loss float64) float64 {
	im, ok := impairments[strings.ToUpper(codec)]
	if !ok {
		im = impairments["PCMU"]
	}
	d := jitter*2 + 10
	r := 93.2 - d/40
	if d >= 160 {
		r = 93.2 - (d-120)/10
	}
	r -= im.ie + (95-im.ie)*loss/(loss+im.bpl)
	r = math.Max(0, math.Min(100, r))
	return round(math.Max(1, 1+0.035*r+0.000007*r*(r-60)*(100-r)), 2)
}

func round(v float64, n int) float64 {
	p := math.Pow10(n)
	return math.Round(v*p) / p
}

// Sweep closes calls that went silent and forgets finished ones. now is used
// both as the wall clock and as the end time of timed-out calls.
func (c *Correlator) Sweep(now time.Time) (changed []*Call) {
	for k, call := range c.Calls {
		idle := now.Sub(call.seen)
		switch {
		case call.State == "ended":
			if idle > lingerEnded {
				delete(c.Calls, k)
			}
			continue
		case call.State == "answered":
			if now.UnixMilli()-call.Answer < c.MaxCall.Milliseconds() || idle < 5*time.Minute {
				continue
			}
			c.end(call, now.UnixMilli(), "lost")
		case (call.Code == 401 || call.Code == 407) && idle > authTimeout:
			c.end(call, call.seen.UnixMilli(), "rejected")
		case call.canceled && idle > cancelTimeout:
			c.end(call, call.seen.UnixMilli(), "canceled")
		case idle > setupTimeout:
			c.end(call, call.seen.UnixMilli(), "timeout")
		default:
			continue
		}
		changed = append(changed, call)
	}
	for k, r := range c.regs {
		if now.Sub(r.seen) > 2*time.Minute {
			delete(c.regs, k)
		}
	}
	return changed
}

// Finish closes everything still open, for a capture file that has ended.
func (c *Correlator) Finish(last time.Time) {
	for _, call := range c.Calls {
		if call.State == "ended" {
			continue
		}
		switch {
		case call.Answer > 0:
			c.end(call, last.UnixMilli(), "lost")
		case call.Code == 401 || call.Code == 407:
			c.end(call, last.UnixMilli(), "rejected")
		case call.canceled:
			c.end(call, last.UnixMilli(), "canceled")
		default:
			c.end(call, last.UnixMilli(), "timeout")
		}
	}
}
