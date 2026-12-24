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
	carrier = netip.MustParseAddrPort("203.0.113.1:5060")
	pbx     = netip.MustParseAddrPort("10.0.0.1:5060")
	proxied = netip.MustParseAddrPort("10.0.0.9:5060")
	t0      = time.Unix(1700000000, 0)
)

type wire struct {
	c    *Correlator
	call *Call
	log  []Message
}

func newWire() *wire {
	return &wire{c: NewCorrelator(func(_ int64, ip netip.Addr) bool { return ip == pbx.Addr() }, time.Hour)}
}

// send feeds "first line|cseq|method|totag" at a number of seconds from t0.
func (w *wire) send(at float64, src, dst netip.AddrPort, first string, seq int, method, toTag string) {
	from, to := "<sip:100@a>;tag=caller", "<sip:200@b>"
	if toTag == "bye-by-callee" {
		from, to = "<sip:200@b>;tag=callee", "<sip:100@a>;tag=caller"
	} else if toTag != "" {
		to += ";tag=" + toTag
	}
	raw := fmt.Sprintf("%s\r\nFrom: %s\r\nTo: %s\r\nCall-ID: one\r\nCSeq: %d %s\r\n\r\n", first, from, to, seq, method)
	ts := t0.Add(time.Duration(at * float64(time.Second)))
	call, _ := w.c.SIP(1, sip.Parse([]byte(raw)), ts, ts, src, dst)
	if call != nil {
		w.call = call
	}
	w.log = append(w.log, Message{CallID: "one", TS: ts.UnixMicro(), Src: src.String(), Dst: dst.String(), Raw: raw})
}

func (w *wire) req(at float64, m string, seq int, tag string) {
	w.send(at, carrier, pbx, m+" sip:200@b SIP/2.0", seq, m, tag)
}
func (w *wire) res(at float64, code string, seq int) {
	w.send(at, pbx, carrier, "SIP/2.0 "+code, seq, "INVITE", "callee")
}

func (w *wire) want(t *testing.T, state, result string, code int) {
	t.Helper()
	if c := w.call; c.State != state || c.Result != result || c.Code != code {
		t.Fatalf("got %s/%s/%d, want %s/%s/%d", c.State, c.Result, c.Code, state, result, code)
	}
}

func TestAnsweredCall(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.res(1.5, "180 Ringing", 1)
	w.want(t, "ringing", "", 180)
	w.res(4, "200 OK", 1)
	w.req(4.1, "ACK", 1, "callee")
	w.req(5, "INVITE", 2, "callee") // hold
	w.res(5.1, "200 OK", 2)
	w.want(t, "answered", "", 200)
	w.send(64, pbx, carrier, "BYE sip:100@a SIP/2.0", 9, "BYE", "bye-by-callee")
	w.want(t, "ended", "completed", 200)
	c := w.call
	if c.End-c.Answer != 60000 || c.Ring-c.Start != 1500 || c.EndedBy != "callee" || c.Direction != "in" || c.PeerIP != "203.0.113.1" {
		t.Fatalf("%+v", c)
	}
	if f := Diagnose(c, w.log); len(f) != 0 {
		t.Fatalf("healthy call has findings: %+v", f)
	}
}

func TestHangupSeenOnlyByItsAnswer(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.res(4, "200 OK", 1)
	w.send(10, pbx, carrier, "SIP/2.0 200 OK", 2, "BYE", "callee")
	w.want(t, "ended", "completed", 200)
	if w.call.EndedBy != "caller" || w.call.End-w.call.Answer != 6000 {
		t.Fatalf("%+v", w.call)
	}
}

func TestChallengeThenBusy(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.res(.1, "407 Proxy Authentication Required", 1)
	if w.call.State == "ended" {
		t.Fatal("a challenge must not end the call")
	}
	w.req(.2, "INVITE", 2, "")
	// Slow to ring: the settled challenge must not time the call out.
	if l := w.c.Sweep(t0.Add(30 * time.Second)); len(l) != 0 {
		t.Fatalf("closed too early: %+v", l[0])
	}
	w.res(31, "486 Busy Here", 2)
	w.want(t, "ended", "busy", 486)
}

func TestUnansweredChallenge(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.res(.1, "401 Unauthorized", 1)
	w.c.Sweep(t0.Add(15 * time.Second))
	w.want(t, "ended", "rejected", 401)
}

func TestCancel(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.res(1, "180 Ringing", 1)
	w.req(9, "CANCEL", 1, "")
	w.res(9.1, "487 Request Terminated", 1)
	w.want(t, "ended", "canceled", 487)
}

func TestProxyFailover(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.send(.1, pbx, proxied, "INVITE sip:200@b SIP/2.0", 1, "INVITE", "")
	w.send(.2, proxied, pbx, "SIP/2.0 503 Service Unavailable", 1, "INVITE", "x")
	if w.call.State == "ended" {
		t.Fatal("a failed branch must not end the call")
	}
	w.res(1, "200 OK", 1)
	w.want(t, "answered", "", 200)
}

func TestSilence(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	w.req(.5, "INVITE", 1, "")
	w.c.Sweep(t0.Add(4 * time.Minute))
	w.want(t, "ended", "timeout", 0)
	if f := Diagnose(w.call, w.log); len(f) == 0 || f[0].Title != "No reply to the call request" {
		t.Fatalf("%+v", f)
	}
	w = newWire()
	w.req(0, "INVITE", 1, "")
	w.res(1, "200 OK", 1)
	w.c.Sweep(t0.Add(50 * time.Minute))
	w.want(t, "answered", "", 200)
	w.c.Sweep(t0.Add(61 * time.Minute))
	w.want(t, "ended", "lost", 200)
}

func TestMissingAck(t *testing.T) {
	w := newWire()
	w.req(0, "INVITE", 1, "")
	for _, at := range []float64{1, 1.5, 2.5} {
		w.res(at, "200 OK", 1)
	}
	w.send(33, pbx, carrier, "BYE sip:100@a SIP/2.0", 9, "BYE", "bye-by-callee")
	Annotate(w.log)
	var titles []string
	for _, f := range Diagnose(w.call, w.log) {
		titles = append(titles, f.Title)
	}
	if s := strings.Join(titles, "; "); !strings.Contains(s, "never confirmed") || !strings.Contains(s, "32 seconds") {
		t.Fatal(s)
	}
}

func TestMOS(t *testing.T) {
	for _, x := range []struct {
		codec        string
		jitter, loss float64
		lo, hi       float64
	}{
		{"PCMA", 0, 0, 4.3, 4.5}, {"pcmu", 0, 0, 4.3, 4.5}, {"opus", 0, 0, 4.3, 4.5},
		{"G729", 0, 0, 4.0, 4.15}, {"G723", 0, 0, 3.8, 4.0}, // the codec itself costs quality
		{"G729", 5, 2, 3.5, 3.9}, {"PCMA", 5, 2, 4.0, 4.3},
		{"PCMA", 30, 20, 1, 2.6}, {"PCMA", 5000, 100, 1, 1},
	} {
		if m := MOS(x.codec, x.jitter, x.loss); m < x.lo || m > x.hi {
			t.Errorf("%s jitter %v loss %v: %v, want %v to %v", x.codec, x.jitter, x.loss, m, x.lo, x.hi)
		}
	}
}
