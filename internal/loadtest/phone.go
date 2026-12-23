// Package loadtest makes Asterisk call a phone inside this program, step by
// step, and measures what the machine and Trunkline do meanwhile.
//
// Asterisk places the calls itself, through call files and an endpoint it
// already has. So nothing in its settings changes and no password is needed.
// The phone listens on 127.0.0.1 only, and calls cannot reach anything else.
package loadtest

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// phone answers every call, sends silence and counts what Asterisk echoes back.
type phone struct {
	sip, rtp, rtcp *net.UDPConn
	hold           func() time.Duration // how long an answered call lasts

	mu       sync.Mutex
	calls    map[string]*call // by Call-ID
	media    map[uint16]*call // by the port Asterisk sends audio from
	count    counts
	codecErr bool // Asterisk offered no G.711
	closing  bool
}

type counts struct {
	arrived, answered, completed int
	sent, echoed                 int // audio packets
}

type call struct {
	raw          string // the INVITE
	from         netip.AddrPort
	tag          string
	answer, end  time.Time // when to answer and when to hang up
	ok           string    // the 200 to repeat until the ACK
	bye          string
	acked, done  bool
	next         time.Time // when to repeat what was not confirmed
	tries        int
	rtpTo        netip.AddrPort
	pt, fill     byte
	seq          uint16
	stamp, ssrc  uint32
	lastResponse string
}

func newPhone(hold func() time.Duration) (*phone, error) {
	p := &phone{hold: hold, calls: map[string]*call{}, media: map[uint16]*call{}}
	local := func(port int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port} }
	var err error
	if p.sip, err = net.ListenUDP("udp4", local(0)); err != nil {
		return nil, err
	}
	for range 50 { // audio needs an even port with the next one free for RTCP
		if p.rtp, err = net.ListenUDP("udp4", local(0)); err != nil {
			break
		}
		port := p.rtp.LocalAddr().(*net.UDPAddr).Port
		if port%2 == 0 {
			if p.rtcp, err = net.ListenUDP("udp4", local(port+1)); err == nil {
				p.rtp.SetReadBuffer(4 << 20)
				go p.readSIP()
				go p.readRTP()
				return p, nil
			}
		}
		p.rtp.Close()
	}
	p.sip.Close()
	return nil, fmt.Errorf("no free ports for audio: %w", err)
}

func (p *phone) close() { p.sip.Close(); p.rtp.Close(); p.rtcp.Close() }

func (p *phone) addr() string { return p.sip.LocalAddr().String() }

func (p *phone) snapshot() (counts, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.count, len(p.calls)
}

// headers returns every value of a header, in order.
func headers(raw, name, short string) (l []string) {
	for _, line := range strings.Split(raw, "\r\n")[1:] {
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			if k = strings.TrimSpace(k); strings.EqualFold(k, name) || short != "" && strings.EqualFold(k, short) {
				l = append(l, strings.TrimSpace(v))
			}
		}
	}
	return l
}

func first(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

func (p *phone) send(s string, to netip.AddrPort) { p.sip.WriteToUDPAddrPort([]byte(s), to) }

func (p *phone) response(status, raw, tag, body string) string {
	var b strings.Builder
	b.WriteString("SIP/2.0 " + status + "\r\n")
	for _, v := range headers(raw, "Via", "v") {
		b.WriteString("Via: " + v + "\r\n")
	}
	to := first(headers(raw, "To", "t"))
	if tag != "" && !strings.Contains(to, ";tag=") {
		to += ";tag=" + tag
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %s\r\nContact: <sip:loadtest@%s>\r\nUser-Agent: Trunkline load test\r\n",
		first(headers(raw, "From", "f")), to, first(headers(raw, "Call-ID", "i")), first(headers(raw, "CSeq", "")), p.addr())
	if body != "" {
		b.WriteString("Content-Type: application/sdp\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return b.String()
}

func (p *phone) readSIP() {
	buf := make([]byte, 65536)
	for {
		n, from, err := p.sip.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		if raw := string(buf[:n]); strings.Contains(raw, "\r\n\r\n") {
			p.mu.Lock()
			p.handle(raw, from, time.Now())
			p.mu.Unlock()
		}
	}
}

func (p *phone) handle(raw string, from netip.AddrPort, now time.Time) {
	id := first(headers(raw, "Call-ID", "i"))
	c := p.calls[id]
	method, _, _ := strings.Cut(raw, " ")
	switch {
	case method == "SIP/2.0":
		if c != nil && c.bye != "" && strings.HasSuffix(first(headers(raw, "CSeq", "")), "BYE") && !strings.HasPrefix(raw, "SIP/2.0 1") {
			p.count.completed++
			p.drop(id)
		}
	case method == "INVITE" && c != nil: // repeated, or a change during the call
		if first(headers(raw, "CSeq", "")) == first(headers(c.raw, "CSeq", "")) {
			p.send(c.lastResponse, from)
		} else {
			p.send(p.response("200 OK", raw, c.tag, p.sdp(c)), from)
		}
	case method == "INVITE" && p.closing:
		p.send(p.response("486 Busy Here", raw, "closing", ""), from)
	case method == "INVITE":
		c = &call{raw: raw, from: from, tag: fmt.Sprintf("%08x", rand.Uint32()), ssrc: rand.Uint32()}
		if !c.offer(raw) {
			p.codecErr = true
			p.send(p.response("488 Not Acceptable Here", raw, c.tag, ""), from)
			return
		}
		p.count.arrived++
		p.calls[id] = c
		c.answer = now.Add(time.Second + time.Duration(rand.IntN(2000))*time.Millisecond)
		c.lastResponse = p.response("180 Ringing", raw, c.tag, "")
		p.send(c.lastResponse, from)
	case method == "ACK":
		if c != nil && !c.acked && c.ok != "" {
			c.acked = true
			p.count.answered++
			p.media[c.rtpTo.Port()] = c
			c.end = now.Add(p.hold())
		}
	case method == "BYE":
		p.send(p.response("200 OK", raw, "", ""), from)
		if c != nil {
			if c.bye == "" && c.acked {
				p.count.completed++
			}
			p.drop(id)
		}
	case method == "CANCEL":
		p.send(p.response("200 OK", raw, "", ""), from)
		if c != nil && c.ok == "" {
			p.send(p.response("487 Request Terminated", c.raw, c.tag, ""), from)
			p.drop(id)
		}
	case method != "":
		p.send(p.response("200 OK", raw, "", ""), from)
	}
}

func (p *phone) drop(id string) {
	if c := p.calls[id]; c != nil {
		delete(p.media, c.rtpTo.Port())
		delete(p.calls, id)
	}
}

// offer reads where Asterisk wants the audio and picks a G.711 codec.
func (c *call) offer(raw string) bool {
	_, body, _ := strings.Cut(raw, "\r\n\r\n")
	for _, l := range strings.Split(body, "\n") {
		f := strings.Fields(strings.TrimSpace(l))
		if len(f) < 4 || f[0] != "m=audio" || f[2] != "RTP/AVP" {
			continue
		}
		var port uint16
		fmt.Sscan(f[1], &port)
		// The address in the SDP can be the public side of a NAT. Asterisk is on this machine.
		c.rtpTo = netip.AddrPortFrom(c.from.Addr(), port)
		for _, pt := range f[3:] {
			if pt == "8" {
				c.pt, c.fill = 8, 0xd5
				return port != 0
			} else if pt == "0" {
				c.pt, c.fill = 0, 0xff
				return port != 0
			}
		}
	}
	return false
}

func (p *phone) sdp(c *call) string {
	return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP %d\r\na=rtpmap:%d %s/8000\r\na=ptime:20\r\na=sendrecv\r\n",
		p.rtp.LocalAddr().(*net.UDPAddr).Port, c.pt, c.pt, map[byte]string{0: "PCMU", 8: "PCMA"}[c.pt])
}

func (p *phone) readRTP() {
	buf := make([]byte, 2048)
	for {
		n, from, err := p.rtp.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		p.mu.Lock()
		if c := p.media[from.Port()]; c != nil && n > 12 && buf[1]&0x7f == c.pt {
			p.count.echoed++
		}
		p.mu.Unlock()
	}
}

// run sends audio every 20 ms and does what is due, until stop is closed.
func (p *phone) run(stop <-chan struct{}) {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			p.mu.Lock()
			for id, c := range p.calls {
				p.step(id, c, now)
			}
			p.mu.Unlock()
		}
	}
}

func (p *phone) step(id string, c *call, now time.Time) {
	switch {
	case c.bye != "":
		if now.After(c.next) {
			if c.tries++; c.tries > 8 {
				p.drop(id)
				return
			}
			p.send(c.bye, c.from)
			c.next = now.Add(500 * time.Millisecond)
		}
	case c.acked:
		if now.After(c.end) {
			c.bye = p.byeFor(c)
			c.tries, c.next = 0, time.Time{}
			return
		}
		pkt := make([]byte, 172)
		pkt[0], pkt[1] = 0x80, c.pt
		binary.BigEndian.PutUint16(pkt[2:], c.seq)
		binary.BigEndian.PutUint32(pkt[4:], c.stamp)
		binary.BigEndian.PutUint32(pkt[8:], c.ssrc)
		for i := 12; i < len(pkt); i++ {
			pkt[i] = c.fill
		}
		c.seq++
		c.stamp += 160
		if _, err := p.rtp.WriteToUDPAddrPort(pkt, c.rtpTo); err == nil {
			p.count.sent++
		}
	case now.After(c.answer) && now.After(c.next):
		if c.ok == "" {
			c.ok = p.response("200 OK", c.raw, c.tag, p.sdp(c))
			c.lastResponse = c.ok
		}
		if c.tries++; c.tries > 16 {
			p.drop(id)
			return
		}
		p.send(c.ok, c.from)
		c.next = now.Add(500 * time.Millisecond)
	}
}

func (p *phone) byeFor(c *call) string {
	h := func(n, s string) string { return first(headers(c.raw, n, s)) }
	uri := h("Contact", "m")
	if _, u, ok := strings.Cut(uri, "<"); ok {
		uri, _, _ = strings.Cut(u, ">")
	}
	return fmt.Sprintf("BYE %s SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK%016x;rport\r\nMax-Forwards: 70\r\nFrom: %s;tag=%s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: 1 BYE\r\nUser-Agent: Trunkline load test\r\nContent-Length: 0\r\n\r\n",
		uri, p.addr(), rand.Uint64(), h("To", "t"), c.tag, h("From", "f"), h("Call-ID", "i"))
}

// hangUp ends every call now. Calls that still ring are refused.
func (p *phone) hangUp() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closing = true
	now := time.Now()
	for id, c := range p.calls {
		if c.ok == "" {
			p.send(p.response("486 Busy Here", c.raw, c.tag, ""), c.from)
			p.drop(id)
		} else if c.end.After(now) {
			c.end = now
		}
	}
}
