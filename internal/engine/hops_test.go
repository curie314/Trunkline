package engine

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"trunkline/internal/sip"
)

var (
	proxy1 = netip.MustParseAddrPort("10.0.0.2:5060")
	phone  = netip.MustParseAddrPort("10.0.0.50:5060")
)

// proxySite is node 1, a proxy at proxy1, in front of node 2, a PBX at pbx.
type proxySite struct{}

func (proxySite) IsProxy(n int64) bool { return n == 1 }
func (proxySite) Place(_ int64, ip netip.Addr) Place {
	return map[netip.Addr]Place{pbx.Addr(): PBX, proxy1.Addr(): Proxy}[ip]
}
func (proxySite) Proxies(n int64) []int64 {
	if n == 1 {
		return nil
	}
	return []int64{1}
}

func proxyWire() *wire {
	w := &wire{c: NewCorrelator(func(n int64, ip netip.Addr) bool {
		return ip == map[int64]netip.Addr{1: proxy1.Addr(), 2: pbx.Addr()}[n]
	}, time.Hour)}
	w.c.Site = proxySite{}
	return w
}

func TestProxyDirection(t *testing.T) {
	inv := "INVITE sip:200@b SIP/2.0"
	for _, x := range []struct {
		name     string
		hops     []netip.AddrPort // the caller, then every next hop the proxy tries
		dir, far string
	}{
		{"from the carrier", []netip.AddrPort{carrier, pbx}, "in", "203.0.113.1"},
		{"refused by the proxy", []netip.AddrPort{carrier}, "in", "203.0.113.1"},
		{"to the carrier", []netip.AddrPort{pbx, carrier}, "out", "203.0.113.1"},
		{"to the second carrier", []netip.AddrPort{pbx, proxied, carrier}, "out", "203.0.113.1"},
		{"to a phone registered on the proxy", []netip.AddrPort{pbx, phone}, "out", "10.0.0.50"},
	} {
		w := proxyWire()
		w.send(0, x.hops[0], proxy1, inv, 1, "INVITE", "")
		for _, h := range x.hops[1:] {
			w.send(.1, proxy1, h, inv, 1, "INVITE", "")
		}
		if w.call.Direction != x.dir || w.call.PeerIP != x.far {
			t.Errorf("%s: %s %s", x.name, w.call.Direction, w.call.PeerIP)
		}
	}
}

func TestProxyQualityAndCounting(t *testing.T) {
	w := proxyWire()
	raw := []byte("INVITE sip:200@b SIP/2.0\r\nFrom: <sip:100@a>;tag=c\r\nTo: <sip:200@b>\r\nCall-ID: one\r\nCSeq: 1 INVITE\r\n\r\n")
	atProxy, _ := w.c.SIP(1, sip.Parse(raw), t0, t0, carrier, proxy1)
	atPBX, _ := w.c.SIP(2, sip.Parse(raw), t0, t0, proxy1, pbx)
	c, _ := w.c.RTCP(2, "one", []byte(`{"report_blocks":[{"fraction_lost":26,"ia_jitter":80}]}`), t0, t0, pbx, carrier)
	if l := w.c.share(c); len(l) != 1 || l[0] != atProxy || atProxy.Reports != 1 || atProxy.MOS != atPBX.MOS {
		t.Fatalf("the proxy has no quality: %+v", atProxy)
	}
	if w.c.dup(atProxy) || !w.c.dup(atPBX) {
		t.Fatal("the leg must count at the proxy only")
	}
}

// sees builds what one server recorded. Each line is "ms from to branch first-line".
func sees(on, callID string, skew int64, lines ...string) (l []Message) {
	for _, s := range lines {
		f := strings.SplitN(s, " ", 5)
		var ms int64
		fmt.Sscan(f[0], &ms)
		tag := ""
		if strings.HasPrefix(f[4], "SIP") {
			tag = ";tag=x"
		}
		method := "INVITE"
		if strings.HasPrefix(f[4], "ACK") {
			method = "ACK"
		}
		l = append(l, Message{CallID: callID, TS: (ms + skew) * 1000, Src: f[1], Dst: f[2], On: []string{on},
			Raw: fmt.Sprintf("%s\r\nVia: SIP/2.0/UDP h;branch=z9hG4bK%s\r\nFrom: <sip:100@a>;tag=c\r\nTo: <sip:200@b>%s\r\nCall-ID: %s\r\nCSeq: 1 %s\r\n\r\n", f[4], f[3], tag, callID, method)})
	}
	return l
}

func labels(ms []Message) string {
	Annotate(ms)
	var s []string
	for _, m := range ms {
		s = append(s, fmt.Sprintf("%s/%s/%d", m.CallID, strings.Fields(m.Label)[0], len(m.On)))
	}
	return strings.Join(s, " ")
}

const (
	cAddr, kAddr, aAddr, pAddr = "203.0.113.1:5060", "10.0.0.2:5060", "10.0.0.1:5060", "10.0.0.50:5060"
	invite                     = " INVITE sip:200@b SIP/2.0"
)

func TestMergeWithClocksApart(t *testing.T) {
	kam := sees("kam", "A", 0,
		"0 "+cAddr+" "+kAddr+" c1"+invite,
		"2 "+kAddr+" "+aAddr+" k1"+invite,
		"40 "+aAddr+" "+kAddr+" k1 SIP/2.0 486 Busy Here",
		"41 "+kAddr+" "+cAddr+" c1 SIP/2.0 486 Busy Here")
	// The PBX calls the phone directly, so the proxy never sees that leg.
	for _, skew := range []int64{0, 90_000, -90_000} {
		ast := sees("ast", "A", skew, "3 "+kAddr+" "+aAddr+" k1"+invite)
		ast = append(ast, sees("ast", "B", skew, "10 "+aAddr+" "+pAddr+" a1"+invite, "30 "+pAddr+" "+aAddr+" a1 SIP/2.0 486 Busy Here")...)
		ast = append(ast, sees("ast", "A", skew, "39 "+aAddr+" "+kAddr+" k1 SIP/2.0 486 Busy Here")...)
		base := append([]Message{}, kam...)
		got := Merge([]Record{{Messages: base}, {Local: map[netip.Addr]bool{pbx.Addr(): true}, Messages: ast}})
		if s := labels(got); s != "A/INVITE/1 A/INVITE/2 B/INVITE/1 B/486/1 A/486/2 A/486/1" {
			t.Errorf("skew %d: %s", skew, s)
		}
		if ts := got[2].TS / 1000; ts != 10 {
			t.Errorf("skew %d: the phone was called at %d ms, want 10", skew, ts)
		}
		for i := 1; i < len(got); i++ {
			if got[i].TS < got[i-1].TS {
				t.Errorf("skew %d: time runs backwards at %d", skew, i)
			}
		}
	}
}

func TestMergeKeepsLostRetransmissions(t *testing.T) {
	k := "2 " + kAddr + " " + aAddr + " k1" + invite
	kam := sees("kam", "A", 0, k, k, k)
	ast := sees("ast", "A", 0, k)
	got := Merge([]Record{{Messages: kam}, {Messages: ast}})
	if s := labels(got); s != "A/INVITE/2 A/INVITE/1 A/INVITE/1" || got[0].Repeat || !got[2].Repeat {
		t.Fatal(s)
	}
	if len(kam[0].On) != 2 || len(Merge(nil)) != 0 {
		t.Fatal("names are missing")
	}
}

func TestHops(t *testing.T) {
	names := map[string]string{"203.0.113.1": "Carrier A", "10.0.0.2": "kam", "10.0.0.1": "ast1", "10.0.0.3": "ast2"}
	own := map[string]string{"10.0.0.2": "kam", "10.0.0.1": "ast1", "10.0.0.3": "ast2"}
	said := func(c *Call, rel []Call, ms []Message) string {
		var s []string
		for _, f := range Hops(c, rel, ms, names, own) {
			s = append(s, f.Level+": "+f.Title+". "+f.Text)
		}
		return strings.Join(s, "\n")
	}
	want := func(what, got string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(got, p) {
				t.Errorf("%s: %q is missing in:\n%s", what, p, got)
			}
		}
		if len(parts) == 0 && got != "" {
			t.Errorf("%s: %s", what, got)
		}
	}
	ended := func(id string, code int) Call { return Call{CallID: id, State: "ended", Code: code} }

	// Outbound: the carrier says 503, Kamailio makes it 500, Asterisk passes that on.
	a := ended("A", 500)
	ms := sees("kam", "A", 0, "0 "+pAddr+" "+kAddr+" p1"+invite, "1 "+kAddr+" "+aAddr+" k1"+invite)
	ms = append(ms, sees("kam", "B", 0, "2 "+aAddr+" "+kAddr+" a1"+invite, "3 "+kAddr+" "+cAddr+" k2"+invite,
		"4 "+cAddr+" "+kAddr+" k2 SIP/2.0 503 Service Unavailable", "5 "+kAddr+" "+aAddr+" a1 SIP/2.0 500 Service Unavailable")...)
	ms = append(ms, sees("kam", "A", 0, "6 "+aAddr+" "+kAddr+" k1 SIP/2.0 500 Server Internal Error", "7 "+kAddr+" "+pAddr+" p1 SIP/2.0 500 Server Internal Error")...)
	want("carrier error", said(&a, []Call{ended("B", 500)}, ms),
		"info: The error came from Carrier A. Carrier A answered 503 Service Unavailable. ast1 and kam passed the error back, and the caller got 500")

	a = ended("A", 403)
	want("refused by the proxy", said(&a, nil, sees("kam", "A", 0, "0 "+cAddr+" "+kAddr+" c1"+invite, "1 "+kAddr+" "+cAddr+" c1 SIP/2.0 403 Blocked")),
		"info: kam refused the call itself")

	a = ended("A", 408)
	dead := []string{"0 " + cAddr + " " + kAddr + " c1" + invite, "0 " + kAddr + " " + cAddr + " c1 SIP/2.0 100 Trying", "1 " + kAddr + " " + aAddr + " k1" + invite, "500 " + kAddr + " " + aAddr + " k1" + invite}
	got := said(&a, nil, sees("kam", "A", 0, append(dead, "3000 "+kAddr+" "+cAddr+" c1 SIP/2.0 408 Request Timeout")...))
	want("dead server", got, "critical: No reply from ast1. kam sent the call request to ast1 2 times", "no record of it from ast1")
	if strings.Contains(got, "refused") || strings.Contains(got, "came from") {
		t.Error(got)
	}

	ok := Call{CallID: "A", State: "ended", Answer: 1, Code: 200}
	second := "10.0.0.3:5060"
	want("failover", said(&ok, nil, sees("kam", "A", 0, append(dead, "3000 "+kAddr+" "+second+" k3"+invite, "3001 "+second+" "+kAddr+" k3 SIP/2.0 200 OK", "3002 "+kAddr+" "+cAddr+" c1 SIP/2.0 200 OK")...)),
		"warning: No reply from ast1.", "Another server was tried")

	want("healthy", said(&ok, nil, sees("kam", "A", 0, "0 "+cAddr+" "+kAddr+" c1"+invite, "1 "+kAddr+" "+aAddr+" k1"+invite, "2 "+aAddr+" "+kAddr+" k1 SIP/2.0 200 OK", "3 "+kAddr+" "+cAddr+" c1 SIP/2.0 200 OK")))
	live := Call{CallID: "A", State: "setup"}
	want("still running", said(&live, nil, sees("kam", "A", 0, dead...)))
}
