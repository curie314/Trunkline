package hep

import (
	"net/netip"
	"reflect"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	for _, ip := range []string{"192.0.2.1:5060", "[2001:db8::1]:5061"} {
		a := netip.MustParseAddrPort(ip)
		in := &Packet{Src: a, Dst: a, Proto: ProtoTCP, Time: time.Unix(1700000000, 123456000), Type: TypeRTCP, CaptureID: 9, Key: "k", CorrelationID: "c@h", Payload: []byte("x")}
		b, err := Encode(in)
		if err != nil {
			t.Fatal(err)
		}
		out, err := Decode(b)
		if err != nil || !reflect.DeepEqual(in, out) {
			t.Fatalf("%v\n%+v\n%+v", err, in, out)
		}
		for i := range b { // truncated input must fail, not panic
			Decode(b[:i])
		}
	}
}

func FuzzDecode(f *testing.F) {
	a := netip.MustParseAddrPort("192.0.2.1:5060")
	b, _ := Encode(&Packet{Src: a, Dst: a, Type: 1, Payload: []byte("x")})
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) { Decode(b) })
}

func TestKamailioTLSCountsAsTCP(t *testing.T) {
	a := netip.MustParseAddrPort("192.0.2.1:5061")
	b, err := Encode(&Packet{Src: a, Dst: a, Proto: 22, Type: TypeSIP, Payload: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := Decode(b); err != nil || p.Proto != ProtoTCP {
		t.Fatal(p, err)
	}
}
