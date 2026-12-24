package engine

import (
	"fmt"
	"net/netip"
	"strings"

	"trunkline/internal/sip"
)

// Message is a stored SIP message as the interface sees it.
type Message struct {
	ID     int64  `json:"id"`
	CallID string `json:"call_id"`
	TS     int64  `json:"ts"` // microseconds
	Src    string `json:"src"`
	Dst    string `json:"dst"`
	Proto  int    `json:"proto"`
	Raw    string `json:"raw"`
	Method string `json:"method"`
	Code   int    `json:"code"`
	Label  string `json:"label"`
	CSeq   int    `json:"cseq"`
	SDP    bool   `json:"sdp"`
	Repeat bool   `json:"repeat"` // retransmission of an earlier message

	On []string `json:"on"` // the servers that recorded it
}

// Annotate fills the parsed fields of messages in time order.
func Annotate(ms []Message) {
	seen := map[string]bool{}
	for i := range ms {
		m := &ms[i]
		p := sip.Parse([]byte(m.Raw))
		if p == nil {
			m.Label = "Unreadable message"
			continue
		}
		m.Method, m.Code, m.CSeq, m.SDP = p.Method, p.Code, p.CSeq, p.SDP() != nil
		m.Label = p.Method
		if !p.Request {
			m.Label = strings.TrimSpace(fmt.Sprintf("%d %s", p.Code, p.Reason))
		}
		id := fmt.Sprint(m.CallID, m.Src, m.Dst, p.Request, p.Method, p.Code, p.CSeq, p.Branch, p.To.Tag)
		m.Repeat = seen[id]
		seen[id] = true
	}
}

type Finding struct {
	Level string `json:"level"` // critical, warning, info
	Title string `json:"title"`
	Text  string `json:"text"`
}

var causes = map[int]string{
	400: "The other side could not parse the request. Compare the request with what the peer expects.",
	401: "The caller did not send valid credentials after the challenge. Check the username and password.",
	403: "The peer refuses this call. Common causes are a wrong password, an address that is not allowed, or a blocked destination.",
	404: "The number does not exist on the peer. Check the dial plan and the number format, including the country prefix.",
	407: "The caller did not send valid credentials after the challenge. Check the trunk username and password.",
	408: "The peer, or a hop behind it, did not answer in time. Check that it is reachable.",
	415: "The peer does not support the body type that was sent.",
	480: "The destination is known but not reachable now. The phone may be unregistered or in do-not-disturb.",
	483: "The call passed too many hops, which usually means a routing loop.",
	484: "The number is incomplete.",
	488: "The two sides have no codec or media setting in common. Compare the SDP in the INVITE with the peer's codec list.",
	491: "Both sides tried to change the call at the same moment.",
	500: "The peer had an internal error. Check its logs at this time.",
	502: "A gateway received a bad reply from the next hop.",
	503: "The peer is overloaded, out of channels, or down.",
	504: "A gateway got no reply from the next hop in time.",
}

// Diagnose explains what went wrong in a call, most serious first.
func Diagnose(c *Call, ms []Message) []Finding {
	var crit, warn, info []Finding
	add := func(l *[]Finding, level, title, format string, a ...any) {
		*l = append(*l, Finding{level, title, fmt.Sprintf(format, a...)})
	}
	var invites, replies, okRepeat, repeats, acks, okInvite int
	var offer, answer *sip.Media
	natSeen := false
	for i := range ms {
		m := &ms[i]
		p := sip.Parse([]byte(m.Raw))
		if p == nil || m.CallID != c.CallID {
			continue
		}
		if m.Repeat {
			repeats++
		}
		if p.Request {
			switch p.Method {
			case "INVITE":
				invites++
				if d := p.SDP(); d != nil && offer == nil {
					offer = d
				}
			case "ACK":
				acks++
			}
		} else {
			if p.Method == "INVITE" {
				replies++
				if p.Code >= 200 && p.Code < 300 {
					okInvite++
					if m.Repeat {
						okRepeat++
					}
					if d := p.SDP(); d != nil && answer == nil {
						answer = d
					}
				}
			}
		}
		if d := p.SDP(); d != nil && !natSeen {
			src, err1 := netip.ParseAddrPort(m.Src)
			med, err2 := netip.ParseAddr(d.IP)
			if err1 == nil && err2 == nil && med.IsPrivate() && !src.Addr().IsPrivate() && !src.Addr().IsLoopback() {
				natSeen = true
				add(&warn, "warning", "Private media address sent over the internet",
					"%s asks for audio at %s, which is not reachable from outside its network. This is a common cause of one-way or missing audio. Check the NAT settings on that side.", src.Addr(), d.IP)
			}
		}
	}

	switch {
	case invites > 0 && replies == 0 && c.State == "ended":
		add(&crit, "critical", "No reply to the call request",
			"The INVITE was sent %d time(s) to %s and nothing came back. Check that the address and port are right and that no firewall blocks them.", invites, c.Dst)
	case c.Result == "timeout":
		add(&crit, "critical", "Call setup stopped halfway",
			"The last status was %d %s and no final answer followed.", c.Code, c.Reason)
	case c.State == "ended" && c.Answer == 0 && c.Code >= 300 && c.Code != 487 && c.Code != 486 && c.Code != 600:
		text := causes[c.Code]
		if text == "" {
			text = "The peer ended the call attempt with this status."
		}
		if c.Code == 408 || c.Code == 480 {
			add(&warn, "warning", fmt.Sprintf("Not answered: %d %s", c.Code, c.Reason), "%s", text)
		} else {
			add(&crit, "critical", fmt.Sprintf("Call refused: %d %s", c.Code, c.Reason), "%s", text)
		}
	case c.Result == "canceled":
		add(&info, "info", "Caller gave up", "The caller hung up %s after the call started, before it was answered.", secs(c.End-c.Start))
	case c.Result == "busy":
		add(&info, "info", "Destination was busy", "The peer answered %d %s.", c.Code, c.Reason)
	}
	if okInvite > 0 && acks == 0 {
		add(&crit, "critical", "Answer was never confirmed",
			"The 200 OK got no ACK, so the call will usually drop after about 32 seconds. The Contact address in the 200 OK is often unreachable because of NAT.")
	} else if okRepeat >= 2 {
		add(&warn, "warning", "Answer was sent several times",
			"The 200 OK was repeated %d times before the ACK arrived. Look for packet loss or a wrong Contact address.", okRepeat)
	}
	if c.Answer > 0 && c.End > 0 {
		if d := c.End - c.Answer; d >= 30000 && d <= 34000 && (acks == 0 || okRepeat > 1) {
			add(&crit, "critical", "Dropped after about 32 seconds", "This length matches the SIP timeout for a missing ACK.")
		}
	}
	if c.Result == "lost" {
		add(&warn, "warning", "No hang-up was seen", "The call has no BYE. The peer may have lost its connection, or the hang-up was not captured. The duration is not reliable.")
	}
	if repeats >= 3 && okRepeat < 2 && replies > 0 {
		add(&warn, "warning", "Messages were repeated", "%d messages were sent more than once. This points to packet loss or a slow peer.", repeats)
	}
	if offer != nil && answer != nil && len(offer.Codecs) > 0 && len(answer.Codecs) > 0 && !shared(offer.Codecs, answer.Codecs) {
		add(&warn, "warning", "No common codec", "One side offered %s, the other answered %s.", strings.Join(offer.Codecs, ", "), strings.Join(answer.Codecs, ", "))
	}
	if c.Reports > 0 && c.MOS < 3.6 {
		add(&warn, "warning", fmt.Sprintf("Poor audio quality, estimated MOS %.1f", c.MOS), "Average loss was %.1f%% and jitter %.0f ms. Without either, %s reaches about %.1f.", c.Loss, c.Jitter, codecName(c.Codec), MOS(c.Codec, 0, 0))
	}
	if pdd := c.Ring - c.Start; c.Ring > 0 && pdd > 6000 {
		add(&warn, "warning", "Slow to start ringing", "It took %s from the call request to the first ringing signal.", secs(pdd))
	}
	return append(append(append([]Finding{}, crit...), warn...), info...)
}

func shared(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if strings.EqualFold(x, y) {
				return true
			}
		}
	}
	return false
}

func codecName(c string) string {
	if c == "" {
		return "a call"
	}
	return c
}

func secs(ms int64) string { return fmt.Sprintf("%.1f seconds", float64(ms)/1000) }
