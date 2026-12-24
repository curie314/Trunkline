package api

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"trunkline/internal/agent"
	"trunkline/internal/engine"
	"trunkline/internal/store"
)

// KPI holds the figures for one period. Rates are nil when nothing was counted.
type KPI struct {
	Attempts int64    `json:"attempts"`
	Answered int64    `json:"answered"`
	Minutes  float64  `json:"minutes"`
	ASR      *float64 `json:"asr"` // answered / finished or answered attempts, %
	NER      *float64 `json:"ner"` // attempts the network delivered, %
	ACD      *float64 `json:"acd"` // seconds, completed calls
	PDD      *float64 `json:"pdd"` // seconds until ringing
	MOS      *float64 `json:"mos"`
}

// Calls still being set up have no outcome yet, so rates leave them out.
// Calls with no hang-up have no reliable length, so ACD leaves them out.
const kpiCols = `COUNT(*), COALESCE(SUM(answer>0),0),
	COALESCE(SUM(CASE WHEN result='completed' AND answer>0 THEN end-answer END),0)/60000.0,
	100.0*SUM(answer>0)/NULLIF(SUM(answer>0 OR state='ended'),0),
	100.0*SUM(answer>0 OR result IN ('busy','noanswer','canceled'))/NULLIF(SUM(answer>0 OR state='ended'),0),
	AVG(CASE WHEN result='completed' AND answer>0 THEN end-answer END)/1000.0,
	AVG(CASE WHEN ring>0 THEN ring-start END)/1000.0,
	AVG(CASE WHEN reports>0 THEN mos END)`

func (k *KPI) dest() []any {
	return []any{&k.Attempts, &k.Answered, &k.Minutes, &k.ASR, &k.NER, &k.ACD, &k.PDD, &k.MOS}
}

func dirFilter(r *http.Request) (string, []any) {
	if d := r.URL.Query().Get("dir"); d == "in" || d == "out" {
		return " AND direction=?", []any{d}
	}
	return "", nil
}

var bucketFor = map[int]int64{60: 60e3, 360: 5 * 60e3, 1440: 15 * 60e3, 10080: 2 * 3600e3, 43200: 6 * 3600e3}

type point struct {
	TS       int64    `json:"ts"`
	Attempts int64    `json:"attempts"`
	Answered int64    `json:"answered"`
	ASR      *float64 `json:"asr"`
	ACD      *float64 `json:"acd"`
	In       *int64   `json:"in"`
	Out      *int64   `json:"out"`
	Other    *int64   `json:"other"`
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, u *User) error {
	ids, err := s.scope(r, u, false)
	if err != nil {
		return err
	}
	mins, _ := strconv.Atoi(r.URL.Query().Get("range"))
	step, ok := bucketFor[mins]
	if !ok {
		mins, step = 60, bucketFor[60]
	}
	dir, dargs := dirFilter(r)
	dir += once(r)
	now := time.Now().UnixMilli()
	// Long periods barely change from one refresh to the next.
	cacheKey := fmt.Sprint(ids, mins, dargs, once(r))
	if b := s.recent.get(cacheKey, map[int]time.Duration{1440: 30 * time.Second, 10080: 5 * time.Minute, 43200: 20 * time.Minute}[mins]); b != nil {
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write(b)
		return err
	}
	span := int64(mins) * 60000
	from := now - span
	where := `FROM calls WHERE ` + store.In("node_id", ids) + ` AND start>=? AND start<?` + dir

	var cur, prev KPI
	if err := s.DB.QueryRow(`SELECT `+kpiCols+` `+where, append([]any{from, now}, dargs...)...).Scan(cur.dest()...); err != nil {
		return err
	}
	if err := s.DB.QueryRow(`SELECT `+kpiCols+` `+where, append([]any{from - span, from}, dargs...)...).Scan(prev.dest()...); err != nil {
		return err
	}

	pts := map[int64]*point{}
	var series []*point
	for t := from / step * step; t <= now; t += step {
		p := &point{TS: t}
		pts[t] = p
		series = append(series, p)
	}
	rows, err := s.DB.Query(`SELECT start/?*?, COUNT(*), SUM(answer>0), 100.0*SUM(answer>0)/NULLIF(SUM(answer>0 OR state='ended'),0),
		AVG(CASE WHEN result='completed' AND answer>0 THEN end-answer END)/1000.0 `+where+` GROUP BY 1`,
		append([]any{step, step, from / step * step, now}, dargs...)...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p point
		if err := rows.Scan(&p.TS, &p.Attempts, &p.Answered, &p.ASR, &p.ACD); err != nil {
			rows.Close()
			return err
		}
		if t := pts[p.TS]; t != nil {
			*t = p
		}
	}
	rows.Close()
	// Peak calls at once in each bucket, over all selected servers together.
	samples := `SELECT ts, calls_in i, calls_out u, calls_other x FROM samples WHERE ` + store.In("node_id", ids) + ` AND ts>=?`
	sargs := []any{step, step, step, step, from / step * step}
	if once(r) != "" {
		samples += ` UNION ALL SELECT ts, -calls_in, -calls_out, -calls_other FROM samples_dup WHERE ` + store.In("node_id", ids) + ` AND ts>=?`
		sargs = append(sargs, from/step*step)
	}
	rows, err = s.DB.Query(`SELECT b, a, c, o FROM (SELECT ts/?*? b, SUM(i) a, SUM(u) c, SUM(x) o,
		ROW_NUMBER() OVER (PARTITION BY ts/?*? ORDER BY SUM(i)+SUM(u)+SUM(x) DESC) n
		FROM (`+samples+`) GROUP BY ts) WHERE n=1`, sargs...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ts, a, c, o int64
		if err := rows.Scan(&ts, &a, &c, &o); err != nil {
			rows.Close()
			return err
		}
		if t := pts[ts]; t != nil {
			t.In, t.Out, t.Other = &a, &c, &o
		}
	}
	rows.Close()

	names, err := s.peerNames(ids)
	if err != nil {
		return err
	}
	type peer struct {
		NodeID int64  `json:"node_id"`
		IP     string `json:"ip"`
		Name   string `json:"name"`
		KPI
	}
	peers, err := store.All(s.DB, func(rs *sql.Rows, p *peer) error {
		err := rs.Scan(append([]any{&p.NodeID, &p.IP}, p.dest()...)...)
		p.Name = names[peerKey{p.NodeID, p.IP}]
		return err
	}, `SELECT node_id, peer_ip, `+kpiCols+` `+where+` GROUP BY 1,2 ORDER BY 3 DESC LIMIT 8`, append([]any{from, now}, dargs...)...)
	if err != nil {
		return err
	}
	type outcome struct {
		Result string `json:"result"`
		Code   int    `json:"code"`
		Reason string `json:"reason"`
		Count  int64  `json:"count"`
	}
	fails, err := store.All(s.DB, func(rs *sql.Rows, o *outcome) error { return rs.Scan(&o.Result, &o.Code, &o.Reason, &o.Count) },
		`SELECT result, code, MAX(reason), COUNT(*) `+where+` AND state='ended' AND answer=0 GROUP BY 1,2 ORDER BY 4 DESC LIMIT 8`,
		append([]any{from, now}, dargs...)...)
	if err != nil {
		return err
	}
	b, err := json.Marshal(map[string]any{"now": now, "step": step, "kpi": cur, "previous": prev, "series": series, "peers": peers, "failures": fails})
	if err != nil {
		return err
	}
	if mins >= 1440 {
		s.recent.put(cacheKey, b)
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(b)
	return err
}

type cached struct {
	at   time.Time
	body []byte
}

// cache keeps finished answers for a short while.
type cache struct {
	mu sync.Mutex
	m  map[string]cached
}

func (c *cache) get(k string, age time.Duration) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok && time.Since(e.at) < age {
		return e.body
	}
	return nil
}

func (c *cache) put(k string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) > 200 {
		c.m = map[string]cached{}
	}
	c.m[k] = cached{time.Now(), b}
}

type peerKey struct {
	node int64
	ip   string
}

func (s *Server) peerNames(ids []int64) (map[peerKey]string, error) {
	rows, err := s.DB.Query(`SELECT node_id, ip, name FROM peers WHERE ` + store.In("node_id", ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[peerKey]string{}
	for rows.Next() {
		var k peerKey
		var n string
		if err := rows.Scan(&k.node, &k.ip, &n); err != nil {
			return nil, err
		}
		m[k] = n
	}
	return m, rows.Err()
}

type liveCall struct {
	engine.Call
	Peer string  `json:"peer"`
	Also []int64 `json:"also,omitempty"` // other servers that recorded the same leg
}

func (s *Server) live(w http.ResponseWriter, r *http.Request, u *User) error {
	ids, err := s.scope(r, u, false)
	if err != nil {
		return err
	}
	names, err := s.peerNames(ids)
	if err != nil {
		return err
	}
	ok := map[int64]bool{}
	for _, id := range ids {
		ok[id] = true
	}
	calls := []liveCall{}
	count := map[string]int{}
	merge := once(r) != ""
	type leg struct {
		customer int64
		id       string
	}
	also := map[leg][]int64{}
	nodes := s.Engine.Nodes()
	legOf := func(c *engine.Call) leg {
		if n := nodes[c.NodeID]; n != nil {
			return leg{n.CustomerID, c.CallID}
		}
		return leg{}
	}
	for _, c := range s.Engine.Active() {
		if !ok[c.NodeID] {
			continue
		}
		if merge && c.Dup {
			also[legOf(&c)] = append(also[legOf(&c)], c.NodeID)
			continue
		}
		count[c.Direction]++
		count[c.State]++
		calls = append(calls, liveCall{Call: c, Peer: names[peerKey{c.NodeID, c.PeerIP}]})
	}
	for i := range calls {
		calls[i].Also = also[legOf(&calls[i].Call)]
		slices.Sort(calls[i].Also)
	}
	total := len(calls)
	if !u.Traces {
		for i := range calls {
			calls[i].hide()
		}
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].Start > calls[j].Start })
	if len(calls) > 1000 {
		calls = calls[:1000]
	}
	// Live rows come from memory, where the database id is not known yet.
	if len(calls) > 0 {
		idOf := map[string]int64{}
		rows, err := s.DB.Query(`SELECT id, node_id, call_id FROM calls WHERE state<>'ended' AND ` + store.In("node_id", ids))
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, n int64
			var cid string
			if err := rows.Scan(&id, &n, &cid); err != nil {
				rows.Close()
				return err
			}
			idOf[strconv.FormatInt(n, 10)+"|"+cid] = id
		}
		rows.Close()
		for i := range calls {
			calls[i].ID = idOf[strconv.FormatInt(calls[i].NodeID, 10)+"|"+calls[i].CallID]
		}
	}
	return reply(w, map[string]any{"now": time.Now().UnixMilli(), "calls": calls, "total": total,
		"in": count["in"], "out": count["out"], "other": count["other"], "answered": count["answered"],
		"ringing": count["ringing"], "setup": count["setup"]})
}

type Metrics struct {
	TS     int64          `json:"ts"`
	CPU    float64        `json:"cpu"`
	Load1  float64        `json:"load1"`
	Mem    float64        `json:"mem"`
	Disk   float64        `json:"disk"`
	RX     float64        `json:"rx"` // bits per second
	TX     float64        `json:"tx"`
	Cores  int            `json:"cores"`
	Uptime int64          `json:"uptime"`
	IPs    []string       `json:"ips,omitempty"`
	Queues *[]agent.Queue `json:"queues,omitempty"`
	QErr   string         `json:"queue_error,omitempty"`
}

func (s *Server) ingestMetrics(w http.ResponseWriter, r *http.Request) error {
	n := s.Engine.NodeByKey(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if n == nil {
		return &httpError{401, "Unknown server key."}
	}
	var m Metrics
	if err := decode(r, &m); err != nil {
		return err
	}
	if _, err := s.DB.Exec(`INSERT OR REPLACE INTO metrics(node_id,ts,cpu,load1,mem,disk,rx,tx,cores,uptime) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		n.ID, time.Now().UnixMilli(), m.CPU, m.Load1, m.Mem, m.Disk, m.RX, m.TX, m.Cores, m.Uptime); err != nil {
		return err
	}
	if m.Queues != nil {
		if err := SaveQueues(s.DB, n.ID, time.Now().UnixMilli(), *m.Queues); err != nil {
			return err
		}
	}
	s.queueErrs.Store(n.ID, short(m.QErr))
	s.Engine.TouchAgent(n.ID)
	var ips []netip.Addr
	for _, a := range m.IPs {
		if ip, err := netip.ParseAddr(a); err == nil {
			ips = append(ips, ip)
		}
	}
	s.Engine.AddLocal(n.ID, ips)
	return reply(w, map[string]bool{"ok": true})
}

type nodeView struct {
	ID         int64      `json:"id"`
	CustomerID int64      `json:"customer_id"`
	Customer   string     `json:"customer"`
	Name       string     `json:"name"`
	Platform   string     `json:"platform"`
	Kind       string     `json:"kind"`
	CaptureID  int64      `json:"capture_id"`
	SourceIP   string     `json:"source_ip"`
	SipIPs     string     `json:"sip_ips"`
	MaxCalls   int64      `json:"max_calls"`
	CreatedAt  int64      `json:"created_at"`
	Calls      int        `json:"calls"`
	LastSIP    int64      `json:"last_sip"`
	LastAgent  int64      `json:"last_agent"`
	Status     string     `json:"status"` // ok, offline, waiting, import
	Metrics    *Metrics   `json:"metrics"`
	Hour       KPI        `json:"hour"`
	Peers      []peerView `json:"peers"`
	QueueError string     `json:"queue_error"` // why queues cannot be read
}
type peerView struct {
	IP   string `json:"ip"`
	Name string `json:"name"`
}

const offlineAfter = 60_000

func status(kind string, now, sipAt, agentAt int64) string {
	switch {
	case kind == "import":
		return "import"
	case agentAt > 0 && now-agentAt > offlineAfter:
		return "offline"
	case agentAt == 0 && sipAt == 0:
		return "waiting"
	}
	return "ok"
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request, u *User) error {
	ids := []int64{}
	for id := range s.Engine.Nodes() {
		if s.canSee(u, id) != nil {
			ids = append(ids, id)
		}
	}
	now := time.Now().UnixMilli()
	active := map[int64]int{}
	for _, c := range s.Engine.Active() {
		active[c.NodeID]++
	}
	list, err := store.All(s.DB, func(rs *sql.Rows, n *nodeView) error {
		return rs.Scan(&n.ID, &n.CustomerID, &n.Customer, &n.Name, &n.Platform, &n.Kind, &n.CaptureID, &n.SourceIP, &n.SipIPs, &n.MaxCalls, &n.CreatedAt)
	}, `SELECT n.id, n.customer_id, c.name, n.name, n.platform, n.kind, n.capture_id, n.source_ip, n.sip_ips, n.max_calls, n.created_at
		FROM nodes n JOIN customers c ON c.id=n.customer_id WHERE `+store.In("n.id", ids)+` ORDER BY n.kind DESC, c.name, n.name`)
	if err != nil {
		return err
	}
	for i := range list {
		n := &list[i]
		n.Calls = active[n.ID]
		if v, ok := s.queueErrs.Load(n.ID); ok {
			n.QueueError = v.(string)
		}
		n.LastSIP, n.LastAgent = s.lastSeen(n.ID)
		n.Status = status(n.Kind, now, n.LastSIP, n.LastAgent)
		var m Metrics
		if s.DB.QueryRow(`SELECT ts,cpu,load1,mem,disk,rx,tx,cores,uptime FROM metrics WHERE node_id=? ORDER BY ts DESC LIMIT 1`, n.ID).
			Scan(&m.TS, &m.CPU, &m.Load1, &m.Mem, &m.Disk, &m.RX, &m.TX, &m.Cores, &m.Uptime) == nil {
			n.Metrics = &m
		}
		if err := s.DB.QueryRow(`SELECT `+kpiCols+` FROM calls WHERE node_id=? AND start>=?`, n.ID, now-3600_000).Scan(n.Hour.dest()...); err != nil {
			return err
		}
		if n.Peers, err = store.All(s.DB, func(rs *sql.Rows, p *peerView) error { return rs.Scan(&p.IP, &p.Name) },
			`SELECT ip, name FROM peers WHERE node_id=? ORDER BY name`, n.ID); err != nil {
			return err
		}
	}
	return reply(w, list)
}

// lastSeen survives a restart by falling back to what is stored.
func (s *Server) lastSeen(id int64) (sipAt, agentAt int64) {
	sipAt, agentAt = s.Engine.Seen(id)
	if agentAt == 0 {
		s.DB.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM metrics WHERE node_id=?`, id).Scan(&agentAt)
	}
	if sipAt == 0 {
		s.DB.QueryRow(`SELECT COALESCE(MAX(start),0) FROM calls WHERE node_id=?`, id).Scan(&sipAt)
	}
	return
}

func (s *Server) nodeMetrics(w http.ResponseWriter, r *http.Request, u *User) error {
	id := pathID(r)
	if s.canSee(u, id) == nil {
		return errNotFound
	}
	mins, _ := strconv.Atoi(r.URL.Query().Get("range"))
	step, ok := bucketFor[mins]
	if !ok {
		mins, step = 60, bucketFor[60]
	}
	from := time.Now().UnixMilli() - int64(mins)*60000
	list, err := store.All(s.DB, func(rs *sql.Rows, m *Metrics) error {
		return rs.Scan(&m.TS, &m.CPU, &m.Load1, &m.Mem, &m.Disk, &m.RX, &m.TX)
	}, `SELECT ts/?*?, AVG(cpu), AVG(load1), AVG(mem), AVG(disk), AVG(rx), AVG(tx) FROM metrics WHERE node_id=? AND ts>=? GROUP BY 1 ORDER BY 1`,
		step, step, id, from)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"step": step, "points": list})
}

const maxHEPBatch = 8 << 20

func (s *Server) ingestHEP(w http.ResponseWriter, r *http.Request) error {
	n := s.Engine.NodeByKey(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if n == nil {
		return &httpError{401, "Unknown server key."}
	}
	zr, err := gzip.NewReader(io.LimitReader(r.Body, maxHEPBatch))
	if err != nil {
		return bad("Expected gzip data.")
	}
	b, err := io.ReadAll(io.LimitReader(zr, maxHEPBatch+1))
	if err != nil || len(b) > maxHEPBatch {
		return bad("The batch could not be read.")
	}
	switch err := s.Engine.IngestBatch(n, b); {
	case errors.Is(err, engine.ErrBusy):
		return &httpError{503, "Busy, send this again."}
	case err != nil:
		return bad("The batch is damaged.")
	}
	return reply(w, map[string]bool{"ok": true})
}

type queueView struct {
	NodeID int64 `json:"node_id"`
	TS     int64 `json:"ts"`
	agent.Queue
}

func (s *Server) queues(w http.ResponseWriter, r *http.Request, u *User) error {
	ids, err := s.scope(r, u, false)
	if err != nil {
		return err
	}
	raw, err := store.All(s.DB, func(rs *sql.Rows, q *queueView) error {
		var data string
		if err := rs.Scan(&q.NodeID, &q.TS, &data); err != nil {
			return err
		}
		return json.Unmarshal([]byte(data), &q.Queue)
	}, `SELECT node_id, ts, data FROM queues WHERE `+store.In("node_id", ids)+` ORDER BY node_id, name`)
	if err != nil {
		return err
	}
	return reply(w, map[string]any{"now": time.Now().UnixMilli(), "queues": raw})
}

// SaveQueues replaces the queue state of one server.
func SaveQueues(db *store.Store, node, ts int64, qs []agent.Queue) error {
	if len(qs) > 500 {
		qs = qs[:500]
	}
	return db.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM queues WHERE node_id=?`, node); err != nil {
			return err
		}
		for _, q := range qs {
			if q.Members == nil {
				q.Members = []agent.Member{}
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO queues VALUES(?,?,?,?)`, node, q.Name, ts, jsonString(q)); err != nil {
				return err
			}
		}
		return nil
	})
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }
