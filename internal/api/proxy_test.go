package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/hep"
	"trunkline/internal/store"
)

// A call from a carrier through Kamailio and Asterisk to a phone on Kamailio:
// two legs, each recorded by both servers.
func TestProxyInFront(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	eng, err := engine.New(db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAdmin(db, "first-run-secret", "First"); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: db, Engine: eng, Web: fstest.MapFS{}}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, base: srv.URL + "/api", c: http.Client{Jar: jar}}
	c.do("POST", "/login", M{"username": "admin", "password": "first-run-secret"}, nil)
	c.do("POST", "/customers", M{"name": "Second"}, nil)
	add := func(customer int, name, platform, ip string) int64 {
		var n struct{ ID int64 }
		if code := c.do("POST", "/nodes", M{"customer_id": customer, "name": name, "platform": platform, "sip_ips": ip}, &n); code != 200 {
			t.Fatal(code)
		}
		return n.ID
	}
	ast, kam := add(1, "ast", "asterisk", "10.0.0.1"), add(1, "kam", "kamailio", "10.0.0.2")
	foreign := add(2, "foreign", "asterisk", "10.0.0.1")

	at := time.Now().Add(-time.Minute)
	seq := 0
	send := func(src, dst, id, branch, first, tag string, nodes ...int64) {
		seq++
		method := strings.Fields(first)[0]
		if method == "SIP/2.0" {
			method = "INVITE"
		}
		to := map[string]string{"A": "12025550100", "B": "101", "R": "12025550100"}[id]
		raw := fmt.Sprintf("%s\r\nVia: SIP/2.0/UDP h;branch=z9hG4bK%s\r\nFrom: <sip:13125550111@a>;tag=c\r\nTo: <sip:%s@b>%s\r\nCall-ID: %s\r\nCSeq: 1 %s\r\n\r\n", first, branch, to, tag, id, method)
		for _, n := range nodes {
			ts := at.Add(time.Duration(seq) * time.Millisecond)
			eng.Apply(n, &hep.Packet{Src: netip.MustParseAddrPort(src + ":5060"), Dst: netip.MustParseAddrPort(dst + ":5060"), Proto: 17, Time: ts, Type: hep.TypeSIP, Payload: []byte(raw)}, ts)
		}
	}
	const carrier, k, a, phone, inv, ok = "203.0.113.1", "10.0.0.2", "10.0.0.1", "10.0.0.50", "INVITE sip:x@b SIP/2.0", "SIP/2.0 200 OK"
	send(carrier, k, "A", "c1", inv, "", kam)
	send(k, a, "A", "k1", inv, "", kam, ast, foreign) // another company may see the same Call-ID
	send(a, k, "B", "a1", inv, "", ast, kam)
	send(k, phone, "B", "k2", inv, "", kam)
	send(phone, k, "B", "k2", ok, ";tag=p", kam)
	send(k, a, "B", "a1", ok, ";tag=p", kam, ast)
	send(a, k, "A", "k1", ok, ";tag=q", kam, ast)
	send(k, carrier, "A", "c1", ok, ";tag=q", kam)
	send(carrier, k, "R", "c9", inv, "", kam) // Kamailio refuses this one itself
	send(k, carrier, "R", "c9", "SIP/2.0 403 Blocked", ";tag=k", kam)
	if err := eng.Flush(); err != nil {
		t.Fatal(err)
	}

	type list struct {
		Calls []struct {
			ID        int64
			CallID    string `json:"call_id"`
			NodeID    int64  `json:"node_id"`
			Direction string
			Also      []int64
			Legs      []struct{ Match bool }
		}
		Summary struct{ Attempts, Answered int }
		Total   int
	}
	count := func(q string) int {
		var l list
		c.do("GET", "/calls?"+q, nil, &l)
		var o struct {
			KPI struct{ Attempts int }
		}
		c.do("GET", "/overview?"+q, nil, &o)
		legs := 0 // the legs of one call share a row
		for _, x := range l.Calls {
			legs += max(1, len(x.Legs))
		}
		if legs != l.Summary.Attempts || o.KPI.Attempts != l.Summary.Attempts {
			t.Errorf("%q: %d legs, %d in the sum, %d in the overview", q, legs, l.Summary.Attempts, o.KPI.Attempts)
		}
		return l.Summary.Attempts
	}
	if got := []int{count(""), count(fmt.Sprint("node=", ast)), count(fmt.Sprint("node=", kam))}; fmt.Sprint(got) != "[4 2 3]" { // 3 legs, and 1 of the other company
		t.Errorf("legs: %v", got)
	}
	var live list
	c.do("GET", "/live", nil, &live)
	if live.Total != 3 || len(live.Calls) != 3 {
		t.Errorf("live: %+v", live)
	}
	for _, x := range live.Calls {
		if x.CallID == "B" && (x.NodeID != kam || x.Direction != "out" || fmt.Sprint(x.Also) != fmt.Sprint([]int64{ast})) {
			t.Errorf("the leg to the phone: %+v", x)
		}
	}

	// From whichever record it is opened, the trace is the same.
	var all []int64
	rows, _ := db.Query(`SELECT id FROM calls WHERE call_id IN ('A','B') AND node_id<>?`, foreign)
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		all = append(all, id)
	}
	rows.Close()
	if len(all) != 4 {
		t.Fatalf("%d records", len(all))
	}
	for _, id := range all {
		var tr struct {
			Messages []struct {
				Label string
				On    []string
			}
			Related []struct{ ID int64 }
			Seen    []struct{ ID int64 }
			Servers map[string]string
		}
		c.do("GET", fmt.Sprint("/calls/", id), nil, &tr)
		both := 0
		for _, m := range tr.Messages {
			both += len(m.On) - 1
		}
		if len(tr.Messages) != 8 || both != 4 || len(tr.Related) != 1 || len(tr.Seen) != 2 || len(tr.Servers) != 2 {
			t.Errorf("trace of record %d: %d messages, %d on both, %+v", id, len(tr.Messages), both, tr)
		}
	}

	// Without the proxy, Asterisk's own records count again. The same when it is not a proxy.
	put := func(platform string) {
		c.do("PUT", fmt.Sprint("/nodes/", kam), M{"name": "kam", "platform": platform, "sip_ips": "10.0.0.2"}, nil)
	}
	put("other")
	if n := count(""); n != 6 {
		t.Errorf("as an ordinary server: %d", n)
	}
	put("kamailio")
	if n := count(""); n != 4 {
		t.Errorf("as a proxy again: %d", n)
	}
	c.do("DELETE", fmt.Sprint("/nodes/", kam), nil, nil)
	if n := count(""); n != 3 {
		t.Errorf("after removing the proxy: %d", n)
	}
}

// A database of 1.1 gets the new column and index, and keeps its calls.
func TestUpgradeFrom11(t *testing.T) {
	file := t.TempDir() + "/t.db"
	db, err := store.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	raw, _ := sql.Open("sqlite", file)
	for _, q := range []string{`DROP INDEX calls_stats2`, `ALTER TABLE calls DROP COLUMN dup`, `DROP TABLE samples_dup`,
		`CREATE INDEX calls_stats ON calls(node_id, start, direction)`,
		`INSERT INTO customers VALUES(1,'x',0)`, `INSERT INTO nodes(id,customer_id,name,key_hash,created_at) VALUES(1,1,'a','k',0)`,
		`INSERT INTO calls VALUES(1,1,'id','','','','','','','','in',1,0,0,2,'ended','failed',500,'','','','','',0,0,0,0)`} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	raw.Close()
	if db, err = store.Open(file); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n, old int
	if err := db.QueryRow(`SELECT COUNT(*) FROM calls WHERE dup=0`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='calls_stats'`).Scan(&old)
	if old != 0 {
		t.Error("the old index is still there")
	}
}
