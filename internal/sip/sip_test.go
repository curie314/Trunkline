package sip

import (
	"strings"
	"testing"
)

const invite = "INVITE sip:+3741@pbx SIP/2.0\r\nv: SIP/2.0/UDP 10.0.0.1:5060;branch=z9hG4bKx\r\nf: \"A; tag=no\" <sip:100;x=1@10.0.0.1:5060>;tag=abc\r\nt: <sip:+3741@pbx>\r\ni: id1@h\r\nCSeq: 7 INVITE\r\nSubject: one\r\n two\r\n\r\nv=0\r\nc=IN IP4 10.0.0.1\r\nm=audio 4000 RTP/AVP 8 101\r\na=rtpmap:101 telephone-event/8000\r\n"

func TestParse(t *testing.T) {
	m := Parse([]byte(invite))
	if m == nil || !m.Request || m.Method != "INVITE" || m.CallID != "id1@h" || m.CSeq != 7 || m.Branch != "z9hG4bKx" {
		t.Fatalf("%+v", m)
	}
	if m.From != (Addr{"100", "10.0.0.1:5060", "abc"}) || m.To != (Addr{"+3741", "pbx", ""}) {
		t.Fatalf("from %+v to %+v", m.From, m.To)
	}
	if s := m.SDP(); s == nil || s.IP != "10.0.0.1" || s.Port != 4000 || len(s.Codecs) != 1 || s.Codecs[0] != "PCMA" {
		t.Fatalf("%+v", s)
	}
	r := Parse([]byte("SIP/2.0 180 Ringing\r\nCall-ID: a\r\nCSeq: 1 INVITE\r\n\r\n"))
	if r == nil || r.Request || r.Code != 180 || r.Method != "INVITE" {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []string{"", "GET / HTTP/1.1\r\n\r\n", "SIP/2.0 99999 x\r\nCall-ID: a\r\nCSeq: 1 INVITE\r\n\r\n", "INVITE sip:a SIP/2.0\r\n\r\n"} {
		if Parse([]byte(bad)) != nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRedact(t *testing.T) {
	in := "REGISTER sip:a SIP/2.0\r\nAuthorization: Digest username=\"u\", response=\"0123456789abcdef\", uri=\"x\"\r\nX: response=\"0123\"\r\n\r\n"
	out := Redact(in)
	if strings.Contains(out, "0123456789abcdef") || len(out) != len(in) || !strings.Contains(out, "X: response=\"0123\"") {
		t.Fatal(out)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(invite))
	f.Fuzz(func(t *testing.T, b []byte) {
		if m := Parse(b); m != nil {
			m.SDP()
			Redact(m.Raw)
		}
	})
}
