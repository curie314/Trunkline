package loadtest

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// A call the way Asterisk makes it: the audio is echoed, then the phone hangs up.
func TestPhone(t *testing.T) {
	p, err := newPhone(func() time.Duration { return 300 * time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	stop := make(chan struct{})
	defer close(stop)
	go p.run(stop)

	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	pbx, audio := listen(), listen()
	defer pbx.Close()
	defer audio.Close()
	go func() {
		b := make([]byte, 2048)
		for {
			n, from, err := audio.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			audio.WriteToUDPAddrPort(b[:n], from)
		}
	}()
	to := p.sip.LocalAddr().(*net.UDPAddr)
	msg := func(method, id, extra, body string) string {
		return fmt.Sprintf("%s sip:loadtest-1@%s SIP/2.0\r\nVia: SIP/2.0/UDP 198.51.100.1:5060;rport;branch=z9hG4bK1\r\nFrom: <sip:loadtest@198.51.100.1>;tag=a\r\nTo: <sip:loadtest-1@%s>%s\r\n"+
			"Contact: <sip:x@198.51.100.1:5060>\r\nCall-ID: %s\r\nCSeq: 7 %s\r\nContent-Length: %d\r\n\r\n%s", method, to, to, extra, id, method, len(body), body)
	}
	read := func(prefix string) string {
		b := make([]byte, 4096)
		for {
			pbx.SetReadDeadline(time.Now().Add(5 * time.Second))
			n, err := pbx.Read(b)
			if err != nil {
				t.Fatalf("waiting for %s: %v", prefix, err)
			}
			if s := string(b[:n]); strings.HasPrefix(s, prefix) {
				return s
			}
		}
	}
	sdp := func(proto, codecs string) string { // the address is the public side of a NAT
		return fmt.Sprintf("v=0\r\nc=IN IP4 198.51.100.1\r\nm=audio %d %s %s\r\n", audio.LocalAddr().(*net.UDPAddr).Port, proto, codecs)
	}

	pbx.WriteTo([]byte(msg("INVITE", "one", "", sdp("RTP/AVP", "9 8 101"))), to)
	read("SIP/2.0 180")
	ok := read("SIP/2.0 200")
	if !strings.Contains(ok, "RTP/AVP 8\r\n") || !strings.Contains(ok, ";tag=") {
		t.Error(ok)
	}
	pbx.WriteTo([]byte(msg("ACK", "one", ";tag=x", "")), to)
	bye := read("BYE sip:x@198.51.100.1:5060 ")
	pbx.WriteTo([]byte("SIP/2.0 200 OK\r\nCall-ID: one\r\nCSeq: 1 BYE\r\nContent-Length: 0\r\n\r\n"), to)
	if !strings.Contains(bye, "To: <sip:loadtest@198.51.100.1>;tag=a\r\n") {
		t.Error(bye)
	}
	time.Sleep(100 * time.Millisecond)
	c, up := p.snapshot()
	if up != 0 || c.arrived != 1 || c.answered != 1 || c.completed != 1 || c.sent < 10 || c.echoed < c.sent-1 {
		t.Errorf("%+v, %d left", c, up)
	}

	// Encrypted audio is not something this phone can do.
	pbx.WriteTo([]byte(msg("INVITE", "two", "", sdp("RTP/SAVP", "8"))), to)
	read("SIP/2.0 488")
	// A call that rings when the test ends is refused, and so is a late one.
	pbx.WriteTo([]byte(msg("INVITE", "three", "", sdp("RTP/AVP", "0"))), to)
	read("SIP/2.0 180")
	p.hangUp()
	read("SIP/2.0 486")
	pbx.WriteTo([]byte(msg("INVITE", "four", "", sdp("RTP/AVP", "0"))), to)
	read("SIP/2.0 486")
	if _, up := p.snapshot(); up != 0 {
		t.Error(up)
	}
}

func TestSteps(t *testing.T) {
	if got := steps(30); !slices.Equal(got, []int{5, 10, 20, 30}) {
		t.Error(got)
	}
	if got := steps(3); !slices.Equal(got, []int{3}) {
		t.Error(got)
	}
}
