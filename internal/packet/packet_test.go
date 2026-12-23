package packet

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func msg(n int) []byte {
	return []byte("OPTIONS sip:a SIP/2.0\r\nCall-ID: x\r\nCSeq: 1 OPTIONS\r\nContent-Length: " + itoa(n) + "\r\n\r\n" + strings.Repeat("b", n))
}
func itoa(n int) string {
	return strings.TrimLeft(string([]byte{byte('0' + n/1000%10), byte('0' + n/100%10), byte('0' + n/10%10), byte('0' + n%10)}), " ")
}

func TestPcapRoundTrip(t *testing.T) {
	var in []Payload
	for i, s := range []string{"192.0.2.1:5060", "[2001:db8::1]:5060"} {
		a := netip.MustParseAddrPort(s)
		b := netip.AddrPortFrom(a.Addr().Next(), 5070)
		in = append(in, Payload{time.Unix(1700000000, int64(i)*1000), a, b, 17, msg(300)}, Payload{time.Unix(1700000001, 0), a, b, 6, msg(5)}, Payload{time.Unix(1700000001, 0), a, b, 6, msg(9)})
	}
	var f bytes.Buffer
	if err := WritePcap(&f, in); err != nil {
		t.Fatal(err)
	}
	var out []Payload
	d := NewDecoder(func(p Payload) { out = append(out, p) })
	if err := ReadPcap(&f, d.Frame); err != nil {
		t.Fatal(err)
	}
	if len(out) != len(in) {
		t.Fatalf("got %d of %d", len(out), len(in))
	}
	for i := range in {
		if !bytes.Equal(in[i].Data, out[i].Data) || in[i].Src != out[i].Src || in[i].Dst != out[i].Dst || !in[i].Time.Equal(out[i].Time) || in[i].Proto != out[i].Proto {
			t.Errorf("message %d differs", i)
		}
	}
	if ReadPcap(strings.NewReader("not a capture"), d.Frame) == nil {
		t.Error("accepted junk")
	}
}

func TestFragmentsAndSegments(t *testing.T) {
	a := netip.MustParseAddrPort("192.0.2.1:5060")
	b := netip.MustParseAddrPort("192.0.2.2:5060")
	var got [][]byte
	d := NewDecoder(func(p Payload) { got = append(got, p.Data) })
	want := msg(2500)
	ip := build(Payload{time.Now(), a, b, 17, want}, nil)[0]
	frag := func(from, to int, more bool) []byte {
		h := append([]byte{}, ip[:20]...)
		w := uint16(from / 8)
		if more {
			w |= 0x2000
		}
		binary.BigEndian.PutUint16(h[2:], uint16(20+to-from))
		binary.BigEndian.PutUint16(h[4:], 77)
		binary.BigEndian.PutUint16(h[6:], w)
		return append(h, ip[20+from:20+to]...)
	}
	now := time.Now()
	d.IP(now, frag(1480, len(ip)-20, false)) // out of order
	d.IP(now, frag(0, 1480, true))
	if len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("fragments: %d messages", len(got))
	}

	got = nil
	stream := append(append([]byte{}, msg(1200)...), msg(40)...)
	k := flowKey{a, b}
	seq := uint32(4294967000) // wraps around
	for i := 0; i < len(stream); i += 500 {
		p := stream[i:min(i+500, len(stream))]
		d.segment(now, k, seq+uint32(i), 0x18, p)
		d.segment(now, k, seq+uint32(i), 0x18, p) // retransmitted
	}
	if len(got) != 2 || len(got[0]) != len(msg(1200)) || len(got[1]) != len(msg(40)) {
		t.Fatalf("segments: %d messages", len(got))
	}
}

func FuzzFrame(f *testing.F) {
	a := netip.MustParseAddrPort("192.0.2.1:5060")
	f.Add(build(Payload{time.Now(), a, a, 17, msg(5)}, nil)[0])
	f.Fuzz(func(t *testing.T, b []byte) {
		d := NewDecoder(func(Payload) {})
		d.IP(time.Now(), b)
		d.Frame(LinkEthernet, time.Now(), b)
		ReadPcap(bytes.NewReader(b), d.Frame)
	})
}
