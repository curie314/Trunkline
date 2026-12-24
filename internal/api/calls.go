package api

import (
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/packet"
	"trunkline/internal/store"
)

var likeEsc = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func contains(v string) string { return "%" + likeEsc.Replace(v) + "%" }

// filter turns the search form into SQL.
func (s *Server) filter(r *http.Request, u *User) (string, []any, error) {
	ids, err := s.scope(r, u, true)
	if err != nil {
		return "", nil, err
	}
	q := r.URL.Query()
	text, kind := searchText(q.Get("q"))
	if !u.Traces && (text != "" && kind == aNumber || q.Get("number") != "" || q.Get("caller") != "" || q.Get("callee") != "") {
		return "", nil, errTraces // a search would reveal the hidden digits
	}
	w, a := store.In("node_id", ids)+once(r), []any{}
	and := func(c string, v ...any) { w += " AND " + c; a = append(a, v...) }
	like := func(col string) string { return col + ` LIKE ? ESCAPE '\'` }
	address := func(v string) {
		if ip, err := netip.ParseAddr(strings.Trim(v, "[]")); err == nil { // 10.0.0.1 is not 10.0.0.11
			host := strings.TrimSuffix(netip.AddrPortFrom(ip, 0).String(), "0")
			and("("+like("src")+" OR "+like("dst")+" OR peer_ip=?)", likeEsc.Replace(host)+"%", likeEsc.Replace(host)+"%", ip.String())
			return
		}
		and("("+like("src")+" OR "+like("dst")+" OR "+like("peer_ip")+")", contains(v), contains(v), contains(v))
	}

	switch {
	case q.Get("last") != "":
		n, err := strconv.ParseInt(q.Get("last"), 10, 32)
		if err != nil || n <= 0 {
			return "", nil, bad("The time range is not valid.")
		}
		and("start>=?", time.Now().UnixMilli()-n*60000)
	case s.lastWeek(r):
		and("start>=?", time.Now().Add(-7*24*time.Hour).UnixMilli())
	}
	switch {
	case text == "":
	case kind == anAddress:
		address(text)
	case kind == aNumber:
		and("("+like("from_user")+" OR "+like("to_user")+" OR call_id=?)", contains(text), contains(text), text)
	case u.Traces:
		and("("+like("call_id")+" OR "+like("from_user")+" OR "+like("to_user")+")", contains(text), contains(text), contains(text))
	default:
		and(like("call_id"), contains(text))
	}
	for _, p := range []struct{ name, cond string }{{"from", "start>=?"}, {"to", "start<?"}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return "", nil, bad("The time range is not valid.")
			}
			and(p.cond, n)
		}
	}
	if v := strings.TrimSpace(q.Get("number")); v != "" {
		and("("+like("from_user")+" OR "+like("to_user")+")", contains(v), contains(v))
	}
	if v := strings.TrimSpace(q.Get("caller")); v != "" {
		and(like("from_user"), contains(v))
	}
	if v := strings.TrimSpace(q.Get("callee")); v != "" {
		and(like("to_user"), contains(v))
	}
	if v := strings.TrimSpace(q.Get("call_id")); v != "" {
		and(like("call_id"), contains(v))
	}
	if v := strings.TrimSpace(q.Get("ip")); v != "" {
		address(v)
	}
	if v := q.Get("dir"); v == "in" || v == "out" {
		and("direction=?", v)
	}
	switch v := q.Get("result"); v {
	case "":
	case "answered":
		and("answer>0")
	case "unanswered":
		and("answer=0 AND state='ended'")
	case "active":
		and("state<>'ended'")
	case "poor":
		and("reports>0 AND mos<3.6")
	default:
		and("result=?", v)
	}
	if v := q.Get("code"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return "", nil, bad("The SIP code must be a number.")
		}
		and("code=?", n)
	}
	for _, p := range []struct{ name, op string }{{"min", ">="}, {"max", "<="}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return "", nil, bad("The duration must be a number of seconds.")
			}
			and("answer>0 AND end>0 AND end-answer"+p.op+"?", int64(n*1000))
		}
	}
	return w, a, nil
}

// lastWeek tells whether a search without a start time covers the last week
// only. A Call-ID or an opened capture file is specific enough for everything.
func (s *Server) lastWeek(r *http.Request) bool {
	q := r.URL.Query()
	n, _ := strconv.ParseInt(q.Get("node"), 10, 64)
	node := s.Engine.Nodes()[n]
	text, kind := searchText(q.Get("q"))
	return q.Get("last") == "" && q.Get("from") == "" && q.Get("call_id") == "" && !(kind == aCallID && len(text) >= 16) && (node == nil || node.Kind != "import")
}

type textKind int

const (
	aCallID textKind = iota // or a name in place of a number
	aNumber
	anAddress
)

var (
	numberLike  = regexp.MustCompile(`^\+?[0-9 ()/-]{1,24}$`)
	addressLike = regexp.MustCompile(`^([0-9]{1,3}\.[0-9.]*|\.[0-9.]+)(:[0-9]*)?$`)
	notDigit    = regexp.MustCompile(`[^0-9]`)
)

// searchText tells what someone typed into the one search box. Numbers lose
// what people add to read them, so +1 (202) 555-0100 finds 12025550100.
func searchText(v string) (string, textKind) {
	v = strings.TrimSpace(v)
	if _, err := netip.ParseAddr(strings.Trim(v, "[]")); err == nil || addressLike.MatchString(v) {
		return v, anAddress
	}
	if d := notDigit.ReplaceAllString(v, ""); d != "" && numberLike.MatchString(v) {
		return d, aNumber
	}
	return v, aCallID
}

const pageSize = 100

func (s *Server) calls(w http.ResponseWriter, r *http.Request, u *User) error {
	where, args, err := s.filter(r, u)
	if err != nil {
		return err
	}
	var k KPI
	if err := s.DB.QueryRow(`SELECT `+kpiCols+` FROM calls WHERE `+where, args...).Scan(k.dest()...); err != nil {
		return err
	}
	node, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64)
	after, out, g := r.URL.Query().Get("after"), []callRow{}, s.grouper()
	// Legs of one call share a row, so a page may take more than one round.
	for {
		page, pargs := where, args
		if after != "" {
			var st, id int64
			if _, err := fmt.Sscanf(after, "%d-%d", &st, &id); err != nil {
				return bad("The page marker is not valid.")
			}
			page += " AND (start,id)<(?,?)"
			pargs = append(append([]any{}, args...), st, id)
		}
		list, err := store.All(s.DB, engine.ScanCall, `SELECT `+engine.CallCols+` FROM calls WHERE `+page+
			` ORDER BY start DESC, id DESC LIMIT `+strconv.Itoa(pageSize+1), pargs...)
		if err != nil {
			return err
		}
		after = ""
		if len(list) > pageSize {
			list = list[:pageSize]
			l := list[pageSize-1]
			after = fmt.Sprintf("%d-%d", l.Start, l.ID)
		}
		rows, err := s.rows(g, list, node, where, args)
		if err != nil {
			return err
		}
		if out = append(out, rows...); after == "" || len(out) >= pageSize/2 {
			break
		}
	}
	if !u.Traces {
		for i := range out {
			out[i].hide()
			for j := range out[i].Legs {
				out[i].Legs[j].hide()
			}
		}
	}
	if d := s.searched(r); d != "" {
		if err := s.recordOnce(r, u.Username, "Searched calls", d); err != nil {
			return err
		}
	}
	return reply(w, map[string]any{"calls": out, "next": after, "summary": k, "week": s.lastWeek(r)})
}

// searched describes a search for particular people. Browsing by result or
// time is not noted.
func (s *Server) searched(r *http.Request) string {
	var d []string
	for _, k := range []string{"q", "number", "caller", "callee", "ip", "call_id"} {
		if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
			if k == "q" {
				_, kind := searchText(v)
				k = map[textKind]string{aNumber: "number", anAddress: "ip", aCallID: "call-id or name"}[kind]
			}
			d = append(d, strings.ReplaceAll(k, "_", "-")+" "+v)
		}
	}
	return strings.Join(d, ", ")
}

func about(c *engine.Call, server string) string {
	return fmt.Sprintf("%s → %s on %s, %s UTC, Call-ID %s", c.FromUser, c.ToUser, server, time.UnixMilli(c.Start).UTC().Format("2006-01-02 15:04:05"), c.CallID)
}

func (c *liveCall) hide() { c.FromUser, c.ToUser = mask(c.FromUser), mask(c.ToUser) }

func (s *Server) named(list []engine.Call) ([]liveCall, error) {
	seen := map[int64]bool{}
	ids := []int64{}
	for _, c := range list {
		if !seen[c.NodeID] {
			seen[c.NodeID] = true
			ids = append(ids, c.NodeID)
		}
	}
	names, err := s.peerNames(ids)
	if err != nil {
		return nil, err
	}
	out := make([]liveCall, len(list))
	for i, c := range list {
		out[i] = liveCall{Call: c, Peer: names[peerKey{c.NodeID, c.PeerIP}]}
	}
	return out, nil
}

var phone = regexp.MustCompile(`^\+?[0-9]+$`)

// cell keeps a spreadsheet from running caller-supplied text as a formula.
func cell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) && !phone.MatchString(v) {
		return "'" + v
	}
	return v
}

func (s *Server) callsCSV(w http.ResponseWriter, r *http.Request, u *User) error {
	where, args, err := s.filter(r, u)
	if err != nil {
		return err
	}
	d := s.searched(r)
	if d == "" {
		d = "no number filter"
	}
	if err := s.record(r, u.Username, "Exported calls to CSV", d); err != nil {
		return err
	}
	rows, err := s.DB.Query(`SELECT `+engine.CallCols+` FROM calls WHERE `+where+` ORDER BY start DESC LIMIT 200000`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="calls.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"start_utc", "server", "direction", "caller", "callee", "peer_ip", "result", "sip_code", "sip_reason",
		"duration_s", "pdd_s", "ended_by", "codec", "mos", "jitter_ms", "loss_pct", "call_id"})
	sec := func(a, b int64) string {
		if a == 0 || b == 0 {
			return ""
		}
		return strconv.FormatFloat(float64(b-a)/1000, 'f', 3, 64)
	}
	num := func(on bool, v float64) string {
		if !on {
			return ""
		}
		return strconv.FormatFloat(v, 'f', 2, 64)
	}
	nodes := s.Engine.Nodes()
	for rows.Next() {
		var c engine.Call
		if err := engine.ScanCall(rows, &c); err != nil {
			return err
		}
		res, name := c.Result, ""
		if res == "" {
			res = c.State
		}
		if n := nodes[c.NodeID]; n != nil {
			name = n.Name
		}
		q := c.Reports > 0
		cw.Write([]string{time.UnixMilli(c.Start).UTC().Format("2006-01-02 15:04:05.000"), cell(name), c.Direction, cell(c.FromUser), cell(c.ToUser),
			c.PeerIP, res, strconv.Itoa(c.Code), cell(c.Reason), sec(c.Answer, c.End), sec(c.Start, c.Ring), c.EndedBy, cell(c.Codec),
			num(q, c.MOS), num(q, c.Jitter), num(q, c.Loss), cell(c.CallID)})
	}
	cw.Flush()
	return nil
}

func (s *Server) findCall(r *http.Request, u *User) (*engine.Call, error) {
	l, err := store.All(s.DB, engine.ScanCall, `SELECT `+engine.CallCols+` FROM calls WHERE id=?`, pathID(r))
	if err != nil {
		return nil, err
	}
	if len(l) == 0 || s.canSee(u, l[0].NodeID) == nil {
		return nil, errNotFound
	}
	return &l[0], nil
}

// related finds the other legs of a call: by the header some platforms add,
// or else by a matching number on the opposite side at the same moment.
func (s *Server) related(c *engine.Call) ([]engine.Call, bool, error) {
	l, err := store.All(s.DB, engine.ScanCall, `SELECT `+engine.CallCols+` FROM calls WHERE id<>? AND id IN (
		SELECT id FROM calls WHERE node_id=? AND related_id=?
		UNION SELECT id FROM calls WHERE node_id=? AND call_id=? AND ?<>''
		UNION SELECT id FROM calls WHERE node_id=? AND related_id=? AND ?<>'') ORDER BY start LIMIT 5`,
		c.ID, c.NodeID, c.CallID, c.NodeID, c.RelatedID, c.RelatedID, c.NodeID, c.RelatedID, c.RelatedID)
	if err != nil || len(l) > 0 {
		return l, true, err
	}
	g := s.grouper()
	if c.Direction == "out" {
		p, err := g.guessFirst(c)
		if p != nil {
			l = append(l, *p)
		}
		return l, false, err
	}
	next, err := g.guessNext(c)
	return append(l, next[:min(len(next), 5)]...), false, err // a queue may ring several phones for one caller
}

// messages returns them as they arrived. Asterisk rounds the time of messages
// it receives to milliseconds, so sorting by time would swap close ones.
func (s *Server) messages(node int64, callIDs []string) ([]engine.Message, error) {
	args := []any{node}
	for _, id := range callIDs {
		args = append(args, id)
	}
	name := ""
	if n := s.Engine.Nodes()[node]; n != nil {
		name = n.Name
	}
	return store.All(s.DB, func(rs *sql.Rows, m *engine.Message) error {
		m.On = []string{name}
		return rs.Scan(&m.ID, &m.CallID, &m.TS, &m.Src, &m.Dst, &m.Proto, &m.Raw)
	}, `SELECT id, call_id, ts, src, dst, proto, raw FROM messages WHERE node_id=? AND call_id IN (?`+strings.Repeat(",?", len(callIDs)-1)+`)
		ORDER BY id LIMIT 2000`, args...)
}

func (s *Server) call(w http.ResponseWriter, r *http.Request, u *User) error {
	c, err := s.findCall(r, u)
	if err != nil {
		return err
	}
	if err := s.recordOnce(r, u.Username, "Viewed call trace", about(c, s.Engine.Nodes()[c.NodeID].Name)); err != nil {
		return err
	}
	p, err := s.path(c)
	if err != nil {
		return err
	}
	msgs, err := s.trace(p, true)
	if err != nil {
		return err
	}
	engine.Annotate(msgs)
	nodes := s.Engine.Nodes()
	quality := []engine.Quality{}
	for _, x := range append([]engine.Call{*c}, p.twins...) {
		// Only the server that carries the audio has these; a proxy has none.
		if quality, err = store.All(s.DB, func(rs *sql.Rows, q *engine.Quality) error {
			return rs.Scan(&q.TS, &q.Src, &q.Dst, &q.Jitter, &q.Loss, &q.MOS)
		}, `SELECT ts, src, dst, jitter, loss, mos FROM quality WHERE node_id=? AND call_id=? ORDER BY ts LIMIT 5000`, x.NodeID, x.CallID); err != nil {
			return err
		}
		if len(quality) > 0 {
			break
		}
	}
	rel, err := s.named(p.related)
	if err != nil {
		return err
	}
	seen, err := s.named(append([]engine.Call{*c}, p.twins...))
	if err != nil {
		return err
	}
	names, err := s.peerNames(p.nodes)
	if err != nil {
		return err
	}
	hosts, own, servers := map[string]string{}, map[string]string{}, map[int64]string{}
	for k, n := range names {
		hosts[k.ip] = n
	}
	// The server of this call comes last, so its name wins for a shared address.
	for _, id := range append(slices.DeleteFunc(s.Engine.Together(c.NodeID), func(id int64) bool { return id == c.NodeID }), c.NodeID) {
		if n := nodes[id]; n != nil {
			if slices.Contains(p.nodes, id) {
				servers[id] = n.Name
			}
			for ip := range n.Local {
				hosts[ip.String()], own[ip.String()] = n.Name, n.Name
			}
		}
	}
	findings := []engine.Finding{}
	if len(msgs) > 0 { // traces are kept for less time than call records
		findings = engine.Diagnose(c, msgs)
		if len(p.nodes) > 1 || nodes[c.NodeID].Proxy() {
			findings = engine.Sort(append(findings, engine.Hops(c, p.related, msgs, hosts, own)...))
		}
	}
	return reply(w, map[string]any{"call": seen[0], "related": rel, "related_certain": p.certain, "seen": seen, "servers": servers,
		"messages": msgs, "quality": quality, "findings": findings, "hosts": hosts, "server": nodes[c.NodeID].Name})
}

func (s *Server) callPcap(w http.ResponseWriter, r *http.Request, u *User) error {
	c, err := s.findCall(r, u)
	if err != nil {
		return err
	}
	p, err := s.path(c)
	if err != nil {
		return err
	}
	msgs, err := s.trace(p, r.URL.Query().Get("related") == "1")
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		return &httpError{404, "The trace for this call is past its retention time."}
	}
	if err := s.record(r, u.Username, "Downloaded pcap", about(c, s.Engine.Nodes()[c.NodeID].Name)); err != nil {
		return err
	}
	var ps []packet.Payload
	for _, m := range msgs {
		src, e1 := netip.ParseAddrPort(m.Src)
		dst, e2 := netip.ParseAddrPort(m.Dst)
		if e1 != nil || e2 != nil {
			continue
		}
		ps = append(ps, packet.Payload{Time: time.UnixMicro(m.TS), Src: src, Dst: dst, Proto: byte(m.Proto), Data: []byte(m.Raw)})
	}
	w.Header().Set("Content-Type", "application/vnd.tcpdump.pcap")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="call-%d.pcap"`, c.ID))
	return packet.WritePcap(w, ps)
}

func (s *Server) regs(w http.ResponseWriter, r *http.Request, u *User) error {
	ids, err := s.scope(r, u, true)
	if err != nil {
		return err
	}
	where, args := store.In("node_id", ids), []any{}
	if v := strings.TrimSpace(r.URL.Query().Get("q")); v != "" {
		where += ` AND (aor LIKE ? ESCAPE '\' OR src LIKE ? ESCAPE '\' OR user_agent LIKE ? ESCAPE '\')`
		args = append(args, contains(v), contains(v), contains(v))
	}
	list, err := store.All(s.DB, func(rs *sql.Rows, g *engine.Reg) error {
		return rs.Scan(&g.NodeID, &g.AOR, &g.Contact, &g.UserAgent, &g.Src, &g.TS, &g.Expires, &g.Code, &g.Reason, &g.CallID)
	}, `SELECT node_id,aor,contact,user_agent,src,ts,expires,code,reason,call_id FROM regs WHERE `+where+` ORDER BY ts DESC LIMIT 2000`, args...)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"now": time.Now().UnixMilli(), "regs": list})
}

func (s *Server) regTrace(w http.ResponseWriter, r *http.Request, u *User) error {
	node, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64)
	n := s.canSee(u, node)
	if n == nil {
		return errNotFound
	}
	msgs, err := s.messages(node, []string{r.URL.Query().Get("call_id")})
	if err != nil {
		return err
	}
	if err := s.recordOnce(r, u.Username, "Viewed registration trace", "Call-ID "+r.URL.Query().Get("call_id")+" on "+n.Name); err != nil {
		return err
	}
	if len(msgs) > 60 { // phones reuse one Call-ID for days
		msgs = msgs[len(msgs)-60:]
	}
	engine.Annotate(msgs)
	hosts := map[string]string{}
	for ip := range n.Local {
		hosts[ip.String()] = n.Name
	}
	return reply(w, map[string]any{"messages": msgs, "hosts": hosts})
}

const maxUpload = 200 << 20

func (s *Server) importPcap(w http.ResponseWriter, r *http.Request, u *User) error {
	select {
	case s.imports <- struct{}{}:
		defer func() { <-s.imports }()
	default:
		return &httpError{429, "Two files are being read already. Try again in a moment."}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		return bad("Choose a capture file.")
	}
	var cust int64
	if u.CustomerID != nil {
		cust = *u.CustomerID
	} else if err := s.DB.QueryRow(`SELECT id FROM customers WHERE id=? OR ?='' ORDER BY id LIMIT 1`,
		r.URL.Query().Get("customer"), r.URL.Query().Get("customer")).Scan(&cust); err != nil {
		return bad("Add a customer first. Each capture file belongs to one.")
	}
	part, err := mr.NextPart()
	if err != nil {
		return bad("Choose a capture file.")
	}
	name := filepath.Base(strings.ReplaceAll(part.FileName(), `\`, "/"))
	if name == "" || name == "." || name == "/" {
		name = "capture.pcap"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	res, err := s.DB.Exec(`INSERT INTO nodes(customer_id,name,platform,kind,key_hash,created_at) VALUES(?,?,'other','import',?,?)`,
		cust, strings.ToValidUTF8(name, ""), engine.HashKey(Token()), time.Now().UnixMilli())
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	calls, msgs, err := s.Engine.Import(id, io.Reader(part))
	if err == nil && msgs == 0 {
		err = bad("No readable SIP was found in this file. Encrypted SIP (TLS) cannot be read from a capture.")
	}
	if err != nil {
		s.DB.Exec(`DELETE FROM nodes WHERE id=?`, id)
		var he *httpError
		if errors.As(err, &he) {
			return err
		}
		return bad("The file could not be read: " + err.Error() + ".")
	}
	if err := s.Engine.Reload(); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Opened capture file", name); err != nil {
		return err
	}
	return reply(w, map[string]any{"node_id": id, "calls": calls, "messages": msgs})
}

func (s *Server) deleteImport(w http.ResponseWriter, r *http.Request, u *User) error {
	n := s.canSee(u, pathID(r))
	if n == nil || n.Kind != "import" {
		return errNotFound
	}
	return s.removeNode(w, r, u, n.ID, "Removed capture file")
}
