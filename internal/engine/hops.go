package engine

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"trunkline/internal/sip"
)

// Record is what one server saw.
type Record struct {
	Local    map[netip.Addr]bool // its own addresses
	Messages []Message
}

// Merge joins the records of several servers into one sequence. A message that
// both ends recorded appears once, with the names of both. The first list sets
// the time; the clocks of the others are brought in line with it.
func Merge(lists []Record) []Message {
	if len(lists) == 0 {
		return []Message{}
	}
	out := lists[0].Messages
	for _, l := range lists[1:] {
		out = merge(out, l.Messages, l.Local)
	}
	return out
}

// hopID names one message on one hop. The top Via branch is made anew by every
// sender, so the same request before and after a proxy has different ones.
func hopID(m *Message) string {
	p := sip.Parse([]byte(m.Raw))
	if p == nil {
		return ""
	}
	// Addresses may differ between the two ends because of NAT, so they only
	// count where a stateless proxy uses the same branch every time.
	addr := ""
	if p.Branch == "" || strings.HasPrefix(p.Branch, "z9hG4bKcydzigwkX") {
		addr = m.Src + m.Dst
	}
	return fmt.Sprint(m.CallID, "|", p.Request, "|", p.Method, "|", p.Code, "|", p.CSeq, "|", p.Branch, "|", p.To.Tag, "|", addr)
}

func merge(base, add []Message, local map[netip.Addr]bool) []Message {
	if len(base) == 0 {
		return add
	}
	at := map[string][]int{} // where each message is in base; retransmissions pair up in order
	for i := range base {
		if id := hopID(&base[i]); id != "" {
			at[id] = append(at[id], i)
		}
	}
	pair := make([]int, len(add))
	// The clock difference follows from messages in both directions, as in NTP:
	// the time on the way is about the same, so half the difference is the clock.
	const none = int64(1) << 62
	came, went := none, none // smallest difference for messages that add received, and sent
	last := -1
	for i := range add {
		pair[i] = -1
		id := hopID(&add[i])
		l := at[id]
		if id == "" || len(l) == 0 {
			continue
		}
		at[id] = l[1:]
		b := &base[l[0]]
		b.On = append(slices.Clone(b.On), add[i].On...)
		d := add[i].TS - b.TS
		if src, err := netip.ParseAddrPort(add[i].Src); err == nil && local[src.Addr()] {
			went = min(went, -d)
		} else {
			came = min(came, d)
		}
		if l[0] > last { // out of order now and then; those only lose their place, not their name
			pair[i], last = l[0], l[0]
		} else {
			pair[i] = -2
		}
	}
	var shift int64
	switch {
	case came != none && went != none:
		shift = (came - went) / 2
	case came != none:
		shift = came
	case went != none:
		shift = -went
	}

	out := make([]Message, 0, len(base)+len(add))
	next := 0 // first message of base that is not placed yet
	for i := range add {
		if pair[i] == -2 {
			continue
		}
		if pair[i] >= 0 {
			out = append(out, base[next:pair[i]+1]...)
			next = pair[i] + 1
			continue
		}
		// Between its neighbours that both servers know, go by time.
		m, end := add[i], len(base)
		m.TS -= shift
		for _, p := range pair[i+1:] {
			if p >= 0 {
				end = p
				break
			}
		}
		for next < end && base[next].TS <= m.TS {
			out = append(out, base[next])
			next++
		}
		if n := len(out); n > 0 {
			m.TS = max(m.TS, out[n-1].TS)
		}
		if next < len(base) {
			m.TS = min(m.TS, max(base[next].TS, tsOf(out)))
		}
		out = append(out, m)
	}
	return append(out, base[next:]...)
}

func tsOf(l []Message) int64 {
	if len(l) == 0 {
		return 0
	}
	return l[len(l)-1].TS
}

// Hops explains where on its way through several servers a call failed: which
// one gave the error first, and which one got no reply. names maps addresses
// to servers and carriers, own only to connected servers.
func Hops(c *Call, related []Call, ms []Message, names, own map[string]string) []Finding {
	host := func(a string) string {
		if p, err := netip.ParseAddrPort(a); err == nil {
			a = p.Addr().String()
		}
		return a
	}
	name := func(h string) string {
		if n := names[h]; n != "" {
			return n
		}
		return h
	}
	type hop struct {
		callID, src, dst string
		sent             int
		replied          bool
		on               []string
	}
	type fail struct {
		callID, src, dst, label string
		code                    int
	}
	var hops []*hop
	byBranch := map[string]*hop{}
	var fails []fail
	for i := range ms {
		m := &ms[i]
		p := sip.Parse([]byte(m.Raw))
		if p == nil || p.Method != "INVITE" {
			continue
		}
		id := m.CallID + "|" + p.Branch
		if p.Request {
			if p.To.Tag != "" {
				continue // hold or transfer within the call
			}
			h := byBranch[id]
			if h == nil {
				h = &hop{callID: m.CallID, src: host(m.Src), dst: host(m.Dst)}
				byBranch[id] = h
				hops = append(hops, h)
			}
			h.sent++
			h.on = append(h.on, m.On...)
			continue
		}
		if h := byBranch[id]; h != nil {
			h.replied = true
		}
		if p.Code >= 400 && p.Code != 401 && p.Code != 407 && p.Code != 487 {
			fails = append(fails, fail{m.CallID, host(m.Src), host(m.Dst), strings.TrimSpace(fmt.Sprintf("%d %s", p.Code, p.Reason)), p.Code})
		}
	}

	var out []Finding
	failed := c.State == "ended" && c.Answer == 0 && c.Code >= 400 && c.Code != 401 && c.Code != 407 && c.Code != 487
	silent := map[string]bool{} // who waited in vain
	told := map[string]bool{}
	for _, h := range hops {
		if h.replied || c.State != "ended" || told[h.src+h.dst] {
			continue
		}
		silent[h.src], told[h.src+h.dst] = true, true
		text := fmt.Sprintf("%s sent the call request to %s %s and got no reply.", name(h.src), name(h.dst), times(h.sent))
		// A connected server that got the request would have recorded it.
		if n := own[h.dst]; n != "" && !slices.Contains(h.on, n) {
			text += fmt.Sprintf(" There is no record of it from %s either, so it was lost on the way, or %s was not running.", n, n)
		}
		level := "critical"
		if slices.ContainsFunc(hops, func(x *hop) bool { return x.callID == h.callID && x.src == h.src && x.replied }) {
			level = "warning"
			text += " Another server was tried and did reply."
		}
		out = append(out, Finding{level, "No reply from " + name(h.dst), text})
	}
	if !failed || len(hops) == 0 {
		return out
	}

	// Follow the error back from what the caller got: a proxy passes on what the
	// last server it tried said, and a PBX what happened on the leg it started.
	before := func(at int, to string, legs func(string) bool) int {
		for i := at - 1; i >= 0; i-- {
			if fails[i].dst == to && legs(fails[i].callID) {
				return i
			}
		}
		return -1
	}
	at := before(len(fails), hops[0].src, func(l string) bool { return l == c.CallID })
	if hops[0].callID != c.CallID || at < 0 {
		at = len(fails) - 1
		for at >= 0 && (fails[at].callID != c.CallID || fails[at].code != c.Code) {
			at--
		}
	}
	if at < 0 {
		return out
	}
	other := func(l string) bool { return slices.ContainsFunc(related, func(r Call) bool { return r.CallID == l }) }
	got, passed := fails[at].label, []string{}
	for {
		f := fails[at]
		next := before(at, f.src, func(l string) bool { return l == f.callID })
		if next < 0 {
			next = before(at, f.src, func(l string) bool { return l != f.callID && other(l) })
		}
		if next < 0 {
			break
		}
		if n := name(f.src); !slices.Contains(passed, n) {
			passed = append(passed, n)
		}
		at = next
	}
	f := fails[at]
	// It may stand at more than one place on the way.
	passed = slices.DeleteFunc(passed, func(n string) bool { return n == name(f.src) })
	switch {
	case silent[f.src]: // gave up waiting, which is explained above
	case len(passed) > 0:
		slices.Reverse(passed)
		text := fmt.Sprintf("%s answered %s. %s passed the error back", name(f.src), f.label, list(passed))
		if f.label != got {
			text += fmt.Sprintf(", and the caller got %s", got)
		}
		out = append(out, Finding{"info", "The error came from " + name(f.src), text + "."})
	case own[f.src] != "" && !slices.ContainsFunc(hops, func(h *hop) bool { return h.src == f.src }):
		out = append(out, Finding{"info", name(f.src) + " refused the call itself",
			fmt.Sprintf("It answered %s and did not pass the call on.", f.label)})
	}
	return out
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func list(l []string) string {
	if len(l) < 2 {
		return strings.Join(l, "")
	}
	return strings.Join(l[:len(l)-1], ", ") + " and " + l[len(l)-1]
}

// Sort puts the most serious findings first.
func Sort(l []Finding) []Finding {
	rank := map[string]int{"critical": 0, "warning": 1, "info": 2}
	slices.SortStableFunc(l, func(a, b Finding) int { return rank[a.Level] - rank[b.Level] })
	return l
}
