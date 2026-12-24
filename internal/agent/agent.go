// Package agent runs on a telephony server. It copies SIP signalling to
// Trunkline and reports the load of the machine.
package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"trunkline/internal/hep"
	"trunkline/internal/packet"
	"trunkline/internal/tlspin"
)

type Config struct {
	Server string // https://monitor.example.com
	Key    string
	Pin    string   // fingerprint of the server's self-signed certificate
	Listen string   // where the HEP export of Asterisk or Kamailio arrives; empty turns it off
	Ports  []uint16 // SIP ports to capture from the network; none turns it off
	AMI    AMIConfig
}

func Run(ctx context.Context, c Config) error {
	out := make(chan []byte, 50000)
	queue := func(b []byte) {
		select {
		case out <- b:
		default: // the link is down or too slow; never hold up the server
		}
	}
	if c.Listen != "" {
		uc, err := net.ListenPacket("udp", c.Listen)
		if err != nil {
			return fmt.Errorf("opening the local capture port: %w", err)
		}
		go func() { <-ctx.Done(); uc.Close() }()
		go func() {
			buf := make([]byte, 65536)
			for ctx.Err() == nil {
				n, _, err := uc.ReadFrom(buf)
				if err == nil && n > 6 && string(buf[:4]) == "HEP3" && int(binary.BigEndian.Uint16(buf[4:])) == n {
					queue(bytes.Clone(buf[:n]))
				}
			}
		}()
		slog.Info("waiting for SIP from Asterisk or Kamailio", "on", c.Listen)
	}
	if len(c.Ports) > 0 {
		dec := packet.NewDecoder(func(p packet.Payload) {
			if b, err := hep.Encode(&hep.Packet{Src: p.Src, Dst: p.Dst, Proto: p.Proto, Time: p.Time, Type: hep.TypeSIP, Payload: p.Data}); err == nil {
				queue(b)
			}
		})
		go func() {
			if err := capture(ctx, c.Ports, dec); err != nil && ctx.Err() == nil {
				slog.Error("packet capture stopped; run the agent as root or with CAP_NET_RAW", "err", err)
				os.Exit(1)
			}
		}()
	}
	go send(ctx, c, out)
	return report(ctx, c)
}

const maxBatch = 1 << 20

// send posts captured packets in batches, over the same HTTPS address as the
// web interface. A batch is retried until the server takes it.
func send(ctx context.Context, c Config, out <-chan []byte) {
	client := &http.Client{Timeout: 30 * time.Second, Transport: tlspin.Transport(c.Pin)}
	url := strings.TrimRight(c.Server, "/") + "/api/ingest/hep"
	failing := false
	for ctx.Err() == nil {
		var batch []byte
		select {
		case <-ctx.Done():
			return
		case b := <-out:
			batch = append(batch, b...)
		}
		linger := time.After(300 * time.Millisecond)
	fill:
		for len(batch) < maxBatch {
			select {
			case b := <-out:
				batch = append(batch, b...)
			case <-linger:
				break fill
			case <-ctx.Done():
				break fill
			}
		}
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		zw.Write(batch)
		zw.Close()
		for wait := time.Second; ; wait = min(wait*2, 30*time.Second) {
			// The last batch still goes out while the agent is stopping.
			rc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			err := postTo(rc, client, url, c.Key, "application/x-hep", "gzip", z.Bytes())
			cancel()
			if err == nil {
				if failing {
					slog.Info("sending captured SIP again")
				}
				failing = false
				break
			}
			var se statusError
			if errors.As(err, &se) && se.code == 400 {
				slog.Warn("the server refused a batch of captured SIP; it was skipped")
				break // sending the same bytes again cannot help
			}
			if !failing {
				slog.Warn("cannot send captured SIP; will keep trying", "err", err)
			}
			failing = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

type sample struct {
	CPU    float64  `json:"cpu"`
	Load1  float64  `json:"load1"`
	Mem    float64  `json:"mem"`
	Disk   float64  `json:"disk"`
	RX     float64  `json:"rx"`
	TX     float64  `json:"tx"`
	Cores  int      `json:"cores"`
	Uptime int64    `json:"uptime"`
	IPs    []string `json:"ips"`
	Queues *[]Queue `json:"queues,omitempty"` // absent when unknown
	QErr   string   `json:"queue_error,omitempty"`
}

type counters struct {
	busy, total, rx, tx float64
	at                  time.Time
}

func report(ctx context.Context, c Config) error {
	client := &http.Client{Timeout: 10 * time.Second, Transport: tlspin.Transport(c.Pin)}
	prev := read()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	first := time.After(2 * time.Second)
	failing, amiFailing := false, false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-first:
		case <-t.C:
		}
		cur := read()
		s := measure(prev, cur)
		if c.AMI.Addr != "" {
			q, err := queues(c.AMI)
			if err == nil {
				s.Queues = &q
			} else {
				s.QErr = err.Error()
				if !amiFailing {
					slog.Warn("cannot read queues from Asterisk", "err", err)
				}
			}
			amiFailing = err != nil
		}
		err := post(ctx, client, c, s)
		prev = cur
		if err != nil && !failing {
			slog.Warn("cannot report server load", "err", err)
		} else if err == nil && failing {
			slog.Info("reporting server load again")
		}
		failing = err != nil
	}
}

func post(ctx context.Context, client *http.Client, c Config, s sample) error {
	b, _ := json.Marshal(s)
	return postTo(ctx, client, strings.TrimRight(c.Server, "/")+"/api/ingest/metrics", c.Key, "application/json", "", b)
}

type statusError struct {
	code   int
	status string
}

func (e statusError) Error() string { return "the server answered " + e.status }

func postTo(ctx context.Context, client *http.Client, url, key, typ, enc string, b []byte) error {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", typ)
	if enc != "" {
		req.Header.Set("Content-Encoding", enc)
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != 200 {
		return statusError{res.StatusCode, res.Status}
	}
	return nil
}

func read() counters {
	c := counters{at: time.Now()}
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		line, _, _ := strings.Cut(string(b), "\n")
		for i, f := range strings.Fields(line) {
			v, _ := strconv.ParseFloat(f, 64)
			if i == 0 || i > 8 { // guest time is already part of user time
				continue
			}
			c.total += v
			if i != 4 && i != 5 { // idle, iowait
				c.busy += v
			}
		}
	}
	if b, err := os.ReadFile("/proc/net/dev"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			name, rest, ok := strings.Cut(l, ":")
			name = strings.TrimSpace(name)
			f := strings.Fields(rest)
			if !ok || len(f) < 9 || !physical(name) {
				continue
			}
			rx, _ := strconv.ParseFloat(f[0], 64)
			tx, _ := strconv.ParseFloat(f[8], 64)
			c.rx, c.tx = c.rx+rx, c.tx+tx
		}
	}
	return c
}

// physical skips loopback, bridges and tunnels, which would count traffic twice.
func physical(name string) bool {
	for _, p := range []string{"lo", "docker", "br-", "veth", "virbr", "tun", "tap", "wg", "bond", "dummy"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

func measure(a, b counters) sample {
	s := sample{Cores: runtime.NumCPU(), IPs: addresses()}
	if d := b.total - a.total; d > 0 {
		s.CPU = 100 * (b.busy - a.busy) / d
	}
	if d := b.at.Sub(a.at).Seconds(); d > 0 {
		s.RX, s.TX = max(0, (b.rx-a.rx)*8/d), max(0, (b.tx-a.tx)*8/d)
	}
	if v, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(v)); len(f) > 0 {
			s.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if v, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(v)); len(f) > 0 {
			u, _ := strconv.ParseFloat(f[0], 64)
			s.Uptime = int64(u)
		}
	}
	if v, err := os.ReadFile("/proc/meminfo"); err == nil {
		m := map[string]float64{}
		for _, l := range strings.Split(string(v), "\n") {
			k, r, _ := strings.Cut(l, ":")
			if f := strings.Fields(r); len(f) > 0 {
				m[k], _ = strconv.ParseFloat(f[0], 64)
			}
		}
		if m["MemTotal"] > 0 {
			s.Mem = 100 * (1 - m["MemAvailable"]/m["MemTotal"])
		}
	}
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil && fs.Blocks > 0 {
		used := float64(fs.Blocks - fs.Bfree)
		s.Disk = 100 * used / (used + float64(fs.Bavail))
	}
	return s
}

func addresses() []string {
	out := []string{}
	l, _ := net.InterfaceAddrs()
	for _, a := range l {
		if p, err := netip.ParsePrefix(a.String()); err == nil && !p.Addr().IsLoopback() && !p.Addr().IsLinkLocalUnicast() {
			out = append(out, p.Addr().String())
		}
	}
	return out
}
