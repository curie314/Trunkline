package packet

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

var ErrPcap = errors.New("this is not a pcap or pcapng file")

const maxFrame = 256 << 10

// ReadPcap feeds every frame of a pcap or pcapng stream to fn.
func ReadPcap(r io.Reader, fn func(link int, ts time.Time, data []byte)) error {
	br := bufio.NewReaderSize(r, 1<<16)
	m, err := br.Peek(4)
	if err != nil {
		return ErrPcap
	}
	if binary.BigEndian.Uint32(m) == 0x0a0d0d0a {
		return readNG(br, fn)
	}
	var bo binary.ByteOrder = binary.LittleEndian
	nano := false
	switch binary.LittleEndian.Uint32(m) {
	case 0xa1b2c3d4:
	case 0xa1b23c4d:
		nano = true
	case 0xd4c3b2a1:
		bo = binary.BigEndian
	case 0x4d3cb2a1:
		bo, nano = binary.BigEndian, true
	default:
		return ErrPcap
	}
	h := make([]byte, 24)
	if _, err := io.ReadFull(br, h); err != nil {
		return ErrPcap
	}
	link := int(bo.Uint32(h[20:]) & 0xffff)
	rh := make([]byte, 16)
	for {
		if _, err := io.ReadFull(br, rh); err != nil {
			return nil // end of file, or a capture cut off mid-record
		}
		n := bo.Uint32(rh[8:])
		if n > maxFrame {
			return errors.New("the capture file is damaged")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(br, data); err != nil {
			return nil
		}
		frac := int64(bo.Uint32(rh[4:]))
		if !nano {
			frac *= 1000
		}
		fn(link, time.Unix(int64(bo.Uint32(rh)), frac), data)
	}
}

func readNG(br *bufio.Reader, fn func(int, time.Time, []byte)) error {
	type iface struct {
		link  int
		units float64 // ticks per second
	}
	var ifs []iface
	var bo binary.ByteOrder = binary.LittleEndian
	h := make([]byte, 8)
	for {
		if _, err := io.ReadFull(br, h); err != nil {
			return nil
		}
		if binary.BigEndian.Uint32(h) == 0x0a0d0d0a {
			magic, err := br.Peek(4)
			if err != nil {
				return ErrPcap
			}
			bo = binary.LittleEndian
			if binary.BigEndian.Uint32(magic) == 0x1a2b3c4d {
				bo = binary.BigEndian
			}
			ifs = nil
		}
		typ, n := bo.Uint32(h), bo.Uint32(h[4:])
		if n < 12 || n > 16<<20 || n%4 != 0 {
			return errors.New("the capture file is damaged")
		}
		b := make([]byte, n-8)
		if _, err := io.ReadFull(br, b); err != nil {
			return nil
		}
		b = b[:len(b)-4]
		switch typ {
		case 1: // interface description
			if len(b) < 8 {
				continue
			}
			f := iface{int(bo.Uint16(b)), 1e6}
			for o := b[8:]; len(o) >= 4; {
				code, l := bo.Uint16(o), int(bo.Uint16(o[2:]))
				pad := (l + 3) &^ 3
				if code == 0 || len(o) < 4+pad {
					break
				}
				if code == 9 && l >= 1 {
					e := o[4]
					f.units = 1
					base := 10.0
					if e&0x80 != 0 {
						base = 2
					}
					for range e & 0x7f {
						f.units *= base
					}
				}
				o = o[4+pad:]
			}
			ifs = append(ifs, f)
		case 6: // enhanced packet
			if len(b) < 20 {
				continue
			}
			id, cl := int(bo.Uint32(b)), int(bo.Uint32(b[12:]))
			if id >= len(ifs) || cl > len(b)-20 {
				continue
			}
			t := uint64(bo.Uint32(b[4:]))<<32 | uint64(bo.Uint32(b[8:]))
			u := uint64(ifs[id].units)
			if u == 0 {
				continue
			}
			ts := time.Unix(int64(t/u), int64(float64(t%u)/float64(u)*1e9))
			fn(ifs[id].link, ts, b[20:20+cl])
		}
	}
}

// WritePcap writes messages as raw IP packets that Wireshark opens directly.
// The IP and transport headers are rebuilt from the captured addresses.
func WritePcap(w io.Writer, msgs []Payload) error {
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h, 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(h[4:], 2)
	binary.LittleEndian.PutUint16(h[6:], 4)
	binary.LittleEndian.PutUint32(h[16:], 262144)
	binary.LittleEndian.PutUint32(h[20:], LinkRaw)
	if _, err := w.Write(h); err != nil {
		return err
	}
	seqs := map[flowKey]uint32{}
	for _, m := range msgs {
		for _, p := range build(m, seqs) {
			rh := make([]byte, 16)
			binary.LittleEndian.PutUint32(rh, uint32(m.Time.Unix()))
			binary.LittleEndian.PutUint32(rh[4:], uint32(m.Time.Nanosecond()/1000))
			binary.LittleEndian.PutUint32(rh[8:], uint32(len(p)))
			binary.LittleEndian.PutUint32(rh[12:], uint32(len(p)))
			if _, err := w.Write(append(rh, p...)); err != nil {
				return err
			}
		}
	}
	return nil
}

func build(m Payload, seqs map[flowKey]uint32) [][]byte {
	data := m.Data
	if len(data) > 65000 {
		data = data[:65000]
	}
	src, dst := m.Src.Addr().AsSlice(), m.Dst.Addr().AsSlice()
	if len(src) != len(dst) {
		return nil
	}
	var seg []byte
	seg = binary.BigEndian.AppendUint16(seg, m.Src.Port())
	seg = binary.BigEndian.AppendUint16(seg, m.Dst.Port())
	proto, ck := byte(17), 6
	if m.Proto == 6 {
		proto, ck = 6, 16
		k := flowKey{m.Src, m.Dst}
		if seqs[k] == 0 {
			seqs[k] = 1
		}
		seg = binary.BigEndian.AppendUint32(seg, seqs[k])
		seg = binary.BigEndian.AppendUint32(seg, max(1, seqs[flowKey{m.Dst, m.Src}]))
		seg = append(seg, 0x50, 0x18, 0xff, 0xff, 0, 0, 0, 0)
		seqs[k] += uint32(len(data))
	} else {
		seg = binary.BigEndian.AppendUint16(seg, uint16(8+len(data)))
		seg = append(seg, 0, 0)
	}
	seg = append(seg, data...)

	pseudo := append(append([]byte{}, src...), dst...)
	pseudo = append(pseudo, 0, proto)
	pseudo = binary.BigEndian.AppendUint16(pseudo, uint16(len(seg)))
	c := checksum(append(pseudo, seg...))
	if c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(seg[ck:], c)

	if len(src) == 4 {
		ip := []byte{0x45, 0}
		ip = binary.BigEndian.AppendUint16(ip, uint16(20+len(seg)))
		ip = append(ip, 0, 0, 0x40, 0, 64, proto, 0, 0)
		ip = append(append(ip, src...), dst...)
		binary.BigEndian.PutUint16(ip[10:], checksum(ip))
		return [][]byte{append(ip, seg...)}
	}
	ip := []byte{0x60, 0, 0, 0}
	ip = binary.BigEndian.AppendUint16(ip, uint16(len(seg)))
	ip = append(ip, proto, 64)
	ip = append(append(ip, src...), dst...)
	return [][]byte{append(ip, seg...)}
}

func checksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return ^uint16(s)
}
