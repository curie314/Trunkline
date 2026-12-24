// Package hep reads and writes HEP3, the capture protocol used by Homer and
// supported natively by Asterisk, FreeSWITCH, Kamailio and OpenSIPS.
package hep

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"time"
)

const (
	TypeSIP  = 1
	TypeRTCP = 5

	ProtoTCP = 6
	ProtoUDP = 17
	protoTLS = 22 // how Kamailio marks SIP over TLS
)

type Packet struct {
	Src, Dst      netip.AddrPort
	Proto         byte // IP protocol
	Time          time.Time
	Type          byte
	CaptureID     uint32
	Key           string
	CorrelationID string
	Payload       []byte
}

var ErrFormat = errors.New("hep: malformed packet")

// maxInflate bounds decompression of a single payload.
const maxInflate = 1 << 20

func Decode(b []byte) (*Packet, error) {
	if len(b) < 6 || string(b[:4]) != "HEP3" {
		return nil, ErrFormat
	}
	total := int(binary.BigEndian.Uint16(b[4:]))
	if total < 6 || total > len(b) {
		return nil, ErrFormat
	}
	b = b[6:total]
	p := &Packet{Proto: ProtoUDP}
	var sip, dip netip.Addr
	var sport, dport uint16
	var sec, usec uint32
	for len(b) > 0 {
		if len(b) < 6 {
			return nil, ErrFormat
		}
		vendor, typ, n := binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:]), int(binary.BigEndian.Uint16(b[4:]))
		if n < 6 || n > len(b) {
			return nil, ErrFormat
		}
		d := b[6:n]
		b = b[n:]
		if vendor != 0 {
			continue
		}
		need := map[uint16]int{2: 1, 3: 4, 4: 4, 5: 16, 6: 16, 7: 2, 8: 2, 9: 4, 10: 4, 11: 1, 12: 4}[typ]
		if len(d) < need {
			return nil, ErrFormat
		}
		switch typ {
		case 2:
			p.Proto = d[0]
			if p.Proto == protoTLS {
				p.Proto = ProtoTCP // what is inside has been decrypted
			}
		case 3, 5:
			sip, _ = netip.AddrFromSlice(d[:need])
		case 4, 6:
			dip, _ = netip.AddrFromSlice(d[:need])
		case 7:
			sport = binary.BigEndian.Uint16(d)
		case 8:
			dport = binary.BigEndian.Uint16(d)
		case 9:
			sec = binary.BigEndian.Uint32(d)
		case 10:
			usec = binary.BigEndian.Uint32(d)
		case 11:
			p.Type = d[0]
		case 12:
			p.CaptureID = binary.BigEndian.Uint32(d)
		case 14:
			p.Key = string(d)
		case 15:
			p.Payload = append([]byte(nil), d...)
		case 16:
			zr, err := zlib.NewReader(bytes.NewReader(d))
			if err != nil {
				return nil, ErrFormat
			}
			out, err := io.ReadAll(io.LimitReader(zr, maxInflate))
			if err != nil {
				return nil, ErrFormat
			}
			p.Payload = out
		case 17:
			p.CorrelationID = string(d)
		}
	}
	if !sip.IsValid() || !dip.IsValid() || p.Payload == nil {
		return nil, ErrFormat
	}
	p.Src = netip.AddrPortFrom(sip.Unmap(), sport)
	p.Dst = netip.AddrPortFrom(dip.Unmap(), dport)
	p.Time = time.Unix(int64(sec), int64(usec)*1000)
	return p, nil
}

func Encode(p *Packet) ([]byte, error) {
	b := []byte("HEP3\x00\x00")
	chunk := func(typ uint16, d []byte) {
		b = binary.BigEndian.AppendUint16(b, 0)
		b = binary.BigEndian.AppendUint16(b, typ)
		b = binary.BigEndian.AppendUint16(b, uint16(len(d)+6))
		b = append(b, d...)
	}
	u16 := func(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
	u32 := func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
	fam, s, d := byte(2), uint16(3), uint16(4)
	if p.Src.Addr().Is6() {
		fam, s, d = 10, 5, 6
	}
	chunk(1, []byte{fam})
	chunk(2, []byte{p.Proto})
	chunk(s, p.Src.Addr().AsSlice())
	chunk(d, p.Dst.Addr().AsSlice())
	chunk(7, u16(p.Src.Port()))
	chunk(8, u16(p.Dst.Port()))
	chunk(9, u32(uint32(p.Time.Unix())))
	chunk(10, u32(uint32(p.Time.Nanosecond()/1000)))
	chunk(11, []byte{p.Type})
	chunk(12, u32(p.CaptureID))
	if p.Key != "" {
		chunk(14, []byte(p.Key))
	}
	if p.CorrelationID != "" {
		chunk(17, []byte(p.CorrelationID))
	}
	if len(b)+6+len(p.Payload) > 65535 {
		return nil, errors.New("hep: payload too large")
	}
	chunk(15, p.Payload)
	binary.BigEndian.PutUint16(b[4:], uint16(len(b)))
	return b, nil
}

// ReadFrame reads one HEP3 packet from a TCP stream.
func ReadFrame(r io.Reader) ([]byte, error) {
	h := make([]byte, 6)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(h[4:]))
	if string(h[:4]) != "HEP3" || n < 6 {
		return nil, ErrFormat
	}
	b := make([]byte, n)
	copy(b, h)
	_, err := io.ReadFull(r, b[6:])
	return b, err
}
