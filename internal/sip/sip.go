// Package sip parses the parts of SIP messages needed to follow calls.
package sip

import (
	"regexp"
	"strconv"
	"strings"
)

type Addr struct {
	User, Host, Tag string
}

type Msg struct {
	Method      string // request method, or the CSeq method for responses
	Request     bool
	URI         string
	Code        int
	Reason      string
	CallID      string
	CSeq        int
	From, To    Addr
	Contact     string
	Branch      string
	UserAgent   string
	RelatedID   string // Call-ID of the other leg, when the PBX announces it
	Expires     int    // -1 when absent
	ContentType string
	Body        string
	Raw         string
}

var compact = map[string]string{
	"i": "call-id", "f": "from", "t": "to", "v": "via", "m": "contact",
	"c": "content-type", "l": "content-length", "s": "subject", "k": "supported",
}

// Looks reports whether b plausibly starts a SIP message.
func Looks(b []byte) bool {
	if len(b) < 16 {
		return false
	}
	head := string(b[:min(len(b), 512)])
	line, _, _ := strings.Cut(head, "\n")
	if strings.HasPrefix(line, "SIP/2.0 ") {
		return true
	}
	if strings.HasSuffix(strings.TrimRight(line, "\r"), " SIP/2.0") {
		return true
	}
	// A very long request URI can push the version past the window.
	if len(head) == 512 && !strings.Contains(head, "\n") {
		m, _, ok := strings.Cut(line, " ")
		return ok && isMethod(m)
	}
	return false
}

func isMethod(s string) bool {
	switch s {
	case "INVITE", "ACK", "BYE", "CANCEL", "REGISTER", "OPTIONS", "PRACK", "SUBSCRIBE",
		"NOTIFY", "PUBLISH", "INFO", "REFER", "MESSAGE", "UPDATE":
		return true
	}
	return false
}

// Parse returns nil when raw is not a usable SIP message.
func Parse(raw []byte) *Msg {
	if !Looks(raw) {
		return nil
	}
	text := string(raw)
	head, body := text, ""
	if i := strings.Index(text, "\r\n\r\n"); i >= 0 {
		head, body = text[:i], text[i+4:]
	} else if i := strings.Index(text, "\n\n"); i >= 0 {
		head, body = text[:i], text[i+2:]
	}
	// Unfold continuation lines.
	lines := strings.Split(strings.ReplaceAll(head, "\r\n", "\n"), "\n")
	un := lines[:1]
	for _, l := range lines[1:] {
		if l != "" && (l[0] == ' ' || l[0] == '\t') && len(un) > 1 {
			un[len(un)-1] += " " + strings.TrimSpace(l)
			continue
		}
		un = append(un, l)
	}

	m := &Msg{Raw: text, Body: body, Expires: -1}
	first := strings.TrimSpace(un[0])
	if rest, ok := strings.CutPrefix(first, "SIP/2.0 "); ok {
		code, reason, _ := strings.Cut(rest, " ")
		n, err := strconv.Atoi(code)
		if err != nil || n < 100 || n > 699 {
			return nil
		}
		m.Code, m.Reason = n, reason
	} else {
		p := strings.Fields(first)
		if len(p) != 3 {
			return nil
		}
		m.Request, m.Method, m.URI = true, p[0], p[1]
	}

	for _, l := range un[1:] {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if full, ok := compact[k]; ok {
			k = full
		}
		switch k {
		case "call-id":
			m.CallID = v
		case "cseq":
			f := strings.Fields(v)
			if len(f) == 2 {
				m.CSeq, _ = strconv.Atoi(f[0])
				if !m.Request {
					m.Method = f[1]
				}
			}
		case "from":
			m.From = ParseAddr(v)
		case "to":
			m.To = ParseAddr(v)
		case "contact":
			if m.Contact == "" {
				m.Contact = v
			}
		case "via":
			if m.Branch == "" {
				m.Branch = param(v, "branch")
			}
		case "user-agent", "server":
			m.UserAgent = v
		case "x-cid", "x-call-id":
			m.RelatedID = v
		case "expires":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				m.Expires = n
			}
		case "content-type":
			m.ContentType = strings.ToLower(v)
		}
	}
	if m.CallID == "" || m.Method == "" {
		return nil
	}
	// A Contact expiry overrides the Expires header (RFC 3261 10.2.1.1).
	if e := param(m.Contact, "expires"); e != "" {
		if n, err := strconv.Atoi(e); err == nil && n >= 0 {
			m.Expires = n
		}
	}
	return m
}

// param reads ";name=value" after the closing angle bracket, if there is one.
func param(v, name string) string {
	if i := strings.LastIndex(v, ">"); i >= 0 {
		v = v[i+1:]
	}
	for i, p := range strings.Split(v, ";") {
		if i == 0 && !strings.Contains(p, "=") {
			continue
		}
		k, val, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.EqualFold(k, name) {
			val, _, _ = strings.Cut(val, ",")
			return strings.Trim(strings.TrimSpace(val), `"`)
		}
	}
	return ""
}

// ParseAddr reads a From, To or Contact style value.
func ParseAddr(v string) Addr {
	a := Addr{Tag: param(v, "tag")}
	uri := v
	if i := strings.LastIndex(v, "<"); i >= 0 {
		uri = v[i+1:]
		if j := strings.Index(uri, ">"); j >= 0 {
			uri = uri[:j]
		}
	}
	a.User, a.Host = SplitURI(uri)
	return a
}

// SplitURI breaks "sip:user:pw@host:port;params" into user and host.
func SplitURI(uri string) (user, host string) {
	uri = strings.TrimSpace(uri)
	if i := strings.Index(uri, ":"); i >= 0 {
		scheme := strings.ToLower(uri[:i])
		uri = uri[i+1:]
		if scheme == "tel" {
			uri, _, _ = strings.Cut(uri, ";")
			return uri, ""
		}
	}
	if i := strings.LastIndex(uri, "@"); i >= 0 {
		user, uri = uri[:i], uri[i+1:]
		user, _, _ = strings.Cut(user, ":")
		user, _, _ = strings.Cut(user, ";")
	}
	host, _, _ = strings.Cut(uri, ";")
	host, _, _ = strings.Cut(host, "?")
	return user, host
}

// Media is the first audio stream described by an SDP body.
type Media struct {
	IP     string
	Port   int
	Codecs []string
	Dir    string
}

var staticCodecs = map[string]string{
	"0": "PCMU", "3": "GSM", "4": "G723", "8": "PCMA", "9": "G722", "18": "G729",
}

// SDP returns the audio description in the message, or nil.
func (m *Msg) SDP() *Media {
	i := strings.Index(m.Body, "v=0")
	if i < 0 {
		return nil
	}
	var sessIP string
	var med *Media
	var pts []string
	names := map[string]string{}
	in := false
	for _, l := range strings.Split(m.Body[i:], "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "m="):
			if med != nil {
				in = false
				continue
			}
			f := strings.Fields(l[2:])
			if len(f) >= 4 && f[0] == "audio" {
				p, _, _ := strings.Cut(f[1], "/")
				port, _ := strconv.Atoi(p)
				med, pts, in = &Media{Port: port, IP: sessIP, Dir: "sendrecv"}, f[3:], true
			}
		case strings.HasPrefix(l, "c="):
			f := strings.Fields(l[2:])
			if len(f) == 3 {
				ip, _, _ := strings.Cut(f[2], "/")
				if med == nil {
					sessIP = ip
				} else if in {
					med.IP = ip
				}
			}
		case in && strings.HasPrefix(l, "a=rtpmap:"):
			pt, enc, _ := strings.Cut(l[9:], " ")
			enc, _, _ = strings.Cut(enc, "/")
			names[pt] = enc
		case in && (l == "a=sendonly" || l == "a=recvonly" || l == "a=inactive" || l == "a=sendrecv"):
			med.Dir = l[2:]
		}
	}
	if med == nil {
		return nil
	}
	for _, pt := range pts {
		n := names[pt]
		if n == "" {
			n = staticCodecs[pt]
		}
		if n != "" && !strings.EqualFold(n, "telephone-event") && !strings.EqualFold(n, "CN") {
			med.Codecs = append(med.Codecs, n)
		}
	}
	return med
}

var digest = regexp.MustCompile(`(?i)(\bresponse\s*=\s*")([0-9a-f]+)(")`)
var authLine = regexp.MustCompile(`(?im)^(proxy-)?authorization\s*:.*$`)

// Redact blanks digest responses, which could be used to crack SIP passwords.
// The length is kept so the message still parses the same way.
func Redact(raw string) string {
	return authLine.ReplaceAllStringFunc(raw, func(l string) string {
		return digest.ReplaceAllStringFunc(l, func(s string) string {
			p := digest.FindStringSubmatch(s)
			return p[1] + strings.Repeat("x", len(p[2])) + p[3]
		})
	})
}
