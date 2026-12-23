// Package packet turns captured frames into SIP payloads and back into pcap.
package packet

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"trunkline/internal/sip"
)

// Link types from the pcap registry.
const (
	LinkNull     = 0
	LinkEthernet = 1
	LinkRaw      = 101
	LinkSLL      = 113
	LinkSLL2     = 276
	LinkIPv4     = 228
	LinkIPv6     = 229
)

// Payload is one SIP message seen on the wire.
type Payload struct {
	Time     time.Time
	Src, Dst netip.AddrPort
	Proto    byte
	Data     []byte
}

type fragKey struct {
	src, dst netip.Addr
	id       uint32
	proto    byte
}
type fragBuf struct {
	parts map[int][]byte
	total int
	first time.Time
}
type flowKey struct{ src, dst netip.AddrPort }
type flow struct {
	next uint32
	buf  []byte
	last time.Time
}

// Decoder extracts SIP from frames, reassembling IP fragments and TCP streams.
// It is not safe for concurrent use.
type Decoder struct {
	Emit  func(Payload)
	frags map[fragKey]*fragBuf
	flows map[flowKey]*flow
}

const (
	maxTracked = 4096
	maxStream  = 256 << 10
)

func NewDecoder(emit func(Payload)) *Decoder {
	return &Decoder{Emit: emit, frags: map[fragKey]*fragBuf{}, flows: map[flowKey]*flow{}}
}

// Frame decodes one link-layer frame.
func (d *Decoder) Frame(link int, ts time.Time, b []byte) {
	switch link {
	case LinkEthernet:
		if len(b) < 14 {
			return
		}
		et := binary.BigEndian.Uint16(b[12:])
		b = b[14:]
		for (et == 0x8100 || et == 0x88a8) && len(b) >= 4 {
			et = binary.BigEndian.Uint16(b[2:])
			b = b[4:]
		}
		if et != 0x0800 && et != 0x86dd {
			return
		}
	case LinkSLL:
		if len(b) < 16 {
			return
		}
		b = b[16:]
	case LinkSLL2:
		if len(b) < 20 {
			return
		}
		b = b[20:]
	case LinkNull:
		if len(b) < 4 {
			return
		}
		b = b[4:]
	case LinkRaw, LinkIPv4, LinkIPv6, 12, 14:
	default:
		return
	}
	d.IP(ts, b)
}

// IP decodes one IP packet.
func (d *Decoder) IP(ts time.Time, b []byte) {
	if len(b) < 20 {
		return
	}
	switch b[0] >> 4 {
	case 4:
		ihl, total := int(b[0]&15)*4, int(binary.BigEndian.Uint16(b[2:]))
		if ihl < 20 || len(b) < ihl {
			return
		}
		// A total of 0 means the kernel offloaded segmentation.
		if total >= ihl && total <= len(b) {
			b = b[:total]
		}
		src, _ := netip.AddrFromSlice(b[12:16])
		dst, _ := netip.AddrFromSlice(b[16:20])
		fl := binary.BigEndian.Uint16(b[6:])
		off, more := int(fl&0x1fff)*8, fl&0x2000 != 0
		data := b[ihl:]
		if off > 0 || more {
			data = d.fragment(ts, fragKey{src, dst, uint32(binary.BigEndian.Uint16(b[4:])), b[9]}, off, more, data)
			if data == nil {
				return
			}
		}
		d.transport(ts, src, dst, b[9], data)
	case 6:
		if len(b) < 40 {
			return
		}
		src, _ := netip.AddrFromSlice(b[8:24])
		dst, _ := netip.AddrFromSlice(b[24:40])
		next, plen, data := b[6], int(binary.BigEndian.Uint16(b[4:])), b[40:]
		if plen > 0 && plen <= len(data) {
			data = data[:plen]
		}
		for range 8 {
			switch next {
			case 0, 43, 60: // extension headers
				if len(data) < 8 {
					return
				}
				n := int(data[1])*8 + 8
				if len(data) < n {
					return
				}
				next, data = data[0], data[n:]
			case 44:
				if len(data) < 8 {
					return
				}
				w := binary.BigEndian.Uint16(data[2:])
				k := fragKey{src, dst, binary.BigEndian.Uint32(data[4:]), data[0]}
				next = data[0]
				if data = d.fragment(ts, k, int(w&^7), w&1 != 0, data[8:]); data == nil {
					return
				}
			default:
				d.transport(ts, src, dst, next, data)
				return
			}
		}
	}
}

func (d *Decoder) fragment(ts time.Time, k fragKey, off int, more bool, data []byte) []byte {
	f := d.frags[k]
	if f == nil || ts.Sub(f.first) > 30*time.Second {
		if len(d.frags) >= maxTracked {
			clear(d.frags)
		}
		f = &fragBuf{parts: map[int][]byte{}, total: -1, first: ts}
		d.frags[k] = f
	}
	if off+len(data) > 65535 {
		delete(d.frags, k)
		return nil
	}
	f.parts[off] = append([]byte(nil), data...)
	if !more {
		f.total = off + len(data)
	}
	if f.total < 0 {
		return nil
	}
	out := make([]byte, 0, f.total)
	for len(out) < f.total {
		p := f.parts[len(out)]
		if len(p) == 0 {
			return nil
		}
		out = append(out, p...)
	}
	delete(d.frags, k)
	return out
}

func (d *Decoder) transport(ts time.Time, sip4, dip4 netip.Addr, proto byte, b []byte) {
	switch proto {
	case 17:
		if len(b) < 8 {
			return
		}
		src := netip.AddrPortFrom(sip4, binary.BigEndian.Uint16(b))
		dst := netip.AddrPortFrom(dip4, binary.BigEndian.Uint16(b[2:]))
		data := b[8:]
		if n := int(binary.BigEndian.Uint16(b[4:])) - 8; n >= 0 && n < len(data) {
			data = data[:n]
		}
		if sip.Looks(data) {
			d.Emit(Payload{ts, src, dst, 17, bytes.Clone(data)})
		}
	case 6:
		if len(b) < 20 {
			return
		}
		src := netip.AddrPortFrom(sip4, binary.BigEndian.Uint16(b))
		dst := netip.AddrPortFrom(dip4, binary.BigEndian.Uint16(b[2:]))
		seq, hl, flags := binary.BigEndian.Uint32(b[4:]), int(b[12]>>4)*4, b[13]
		if hl < 20 || len(b) < hl {
			return
		}
		d.segment(ts, flowKey{src, dst}, seq, flags, b[hl:])
	}
}

func (d *Decoder) segment(ts time.Time, k flowKey, seq uint32, flags byte, data []byte) {
	if flags&0x07 != 0 && len(data) == 0 { // FIN, SYN, RST
		delete(d.flows, k)
		return
	}
	if len(data) == 0 {
		return
	}
	f := d.flows[k]
	if f != nil && seq != f.next {
		if int32(seq-f.next) < 0 {
			end := seq + uint32(len(data))
			if int32(end-f.next) <= 0 {
				return // pure retransmission
			}
			data = data[f.next-seq:]
			seq = f.next
		} else {
			f.buf = nil // lost segment: resynchronise on the next message
			f.next = seq
		}
	}
	if f == nil {
		if len(d.flows) >= maxTracked {
			clear(d.flows)
		}
		f = &flow{}
		d.flows[k] = f
	}
	f.next = seq + uint32(len(data))
	f.last = ts
	if len(f.buf) == 0 {
		data = bytes.TrimLeft(data, "\r\n") // keep-alives
		if !sip.Looks(data) {
			return
		}
	}
	f.buf = append(f.buf, data...)
	for len(f.buf) > 0 {
		n := messageLen(f.buf)
		if n < 0 {
			if len(f.buf) > maxStream {
				f.buf = nil
			}
			return
		}
		if n > len(f.buf) {
			return
		}
		d.Emit(Payload{ts, k.src, k.dst, 6, bytes.Clone(f.buf[:n])})
		f.buf = append([]byte(nil), bytes.TrimLeft(f.buf[n:], "\r\n")...)
		if len(f.buf) > 0 && len(f.buf) >= 16 && !sip.Looks(f.buf) {
			f.buf = nil
		}
	}
}

// messageLen returns the full size of the SIP message at the start of b, or -1
// while its headers are incomplete.
func messageLen(b []byte) int {
	i := bytes.Index(b, []byte("\r\n\r\n"))
	if i < 0 {
		return -1
	}
	n := 0
	for _, l := range strings.Split(string(b[:i]), "\r\n") {
		k, v, _ := strings.Cut(l, ":")
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "content-length" || k == "l" {
			if c, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && c >= 0 && c < maxStream {
				n = c
			}
		}
	}
	return i + 4 + n
}
