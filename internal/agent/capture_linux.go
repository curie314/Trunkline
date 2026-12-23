package agent

import (
	"context"
	"errors"
	"math/bits"
	"time"
	"unsafe"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"trunkline/internal/packet"
)

// filter accepts TCP and UDP on the given ports, plus later IP fragments,
// which carry no port. The kernel drops everything else, audio included.
func filter(ports []uint16) ([]bpf.RawInstruction, error) {
	const accept, drop = 1 << 18, 0
	n := len(ports)
	check := func(load bpf.Instruction, load2 bpf.Instruction) []bpf.Instruction {
		// Layout: load, n jumps, load2, n jumps, drop, accept.
		out := []bpf.Instruction{load}
		for i, p := range ports {
			out = append(out, bpf.JumpIf{Cond: bpf.JumpEqual, Val: uint32(p), SkipTrue: uint8((n - i - 1) + 1 + n + 1)})
		}
		out = append(out, load2)
		for i, p := range ports {
			out = append(out, bpf.JumpIf{Cond: bpf.JumpEqual, Val: uint32(p), SkipTrue: uint8(n - i)})
		}
		return append(out, bpf.RetConstant{Val: drop}, bpf.RetConstant{Val: accept})
	}
	v4 := append([]bpf.Instruction{
		bpf.LoadAbsolute{Off: 9, Size: 1},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 17, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 6, SkipTrue: 1},
		bpf.RetConstant{Val: drop},
		bpf.LoadAbsolute{Off: 6, Size: 2},
		bpf.JumpIf{Cond: bpf.JumpBitsNotSet, Val: 0x1fff, SkipTrue: 1},
		bpf.RetConstant{Val: accept},
		bpf.LoadMemShift{Off: 0},
	}, check(bpf.LoadIndirect{Off: 0, Size: 2}, bpf.LoadIndirect{Off: 2, Size: 2})...)
	v6 := append([]bpf.Instruction{
		bpf.LoadAbsolute{Off: 6, Size: 1},
		bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: 44, SkipTrue: 1},
		bpf.RetConstant{Val: accept},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 17, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 6, SkipTrue: 1},
		bpf.RetConstant{Val: drop},
	}, check(bpf.LoadAbsolute{Off: 40, Size: 2}, bpf.LoadAbsolute{Off: 42, Size: 2})...)
	prog := []bpf.Instruction{
		bpf.LoadAbsolute{Off: 0, Size: 1},
		bpf.ALUOpConstant{Op: bpf.ALUOpShiftRight, Val: 4},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 4, SkipTrue: 2},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: 6, SkipTrue: uint8(1 + len(v4))},
		bpf.RetConstant{Val: drop},
	}
	return bpf.Assemble(append(append(prog, v4...), v6...))
}

func capture(ctx context.Context, ports []uint16, dec *packet.Decoder) error {
	if len(ports) == 0 || len(ports) > 32 {
		return errors.New("give 1 to 32 SIP ports")
	}
	raw, err := filter(ports)
	if err != nil {
		return err
	}
	// A cooked socket hands over the packet from its IP header on, whatever
	// kind of interface it came from.
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	prog := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		prog[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	if err := unix.SetsockoptSockFprog(fd, unix.SOL_SOCKET, unix.SO_ATTACH_FILTER, &unix.SockFprog{Len: uint16(len(prog)), Filter: (*unix.SockFilter)(unsafe.Pointer(&prog[0]))}); err != nil {
		return err
	}
	unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 8<<20)
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: bits.ReverseBytes16(unix.ETH_P_ALL)}); err != nil {
		return err
	}
	lo := 1 // the loopback interface always has index 1
	buf := make([]byte, 256<<10)
	for ctx.Err() == nil {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) || errors.Is(err, unix.ENETDOWN) {
				continue
			}
			return err
		}
		if a, ok := from.(*unix.SockaddrLinklayer); ok && a.Ifindex == lo && a.Pkttype == unix.PACKET_OUTGOING {
			continue // loopback shows each packet twice
		}
		dec.IP(time.Now(), buf[:n])
	}
	return nil
}
