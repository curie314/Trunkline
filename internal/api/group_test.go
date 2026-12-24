package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

type listed struct {
	Calls []struct {
		CallID  string `json:"call_id"`
		Certain bool
		Legs    []struct {
			CallID string `json:"call_id"`
			Match  bool
		}
	}
	Next    string
	Summary struct{ Attempts int }
	Week    bool
}

// row writes a call as "first+second!" where ! marks the legs that match.
func (l *listed) rows() string {
	var out []string
	for _, c := range l.Calls {
		if len(c.Legs) == 0 {
			out = append(out, c.CallID)
			continue
		}
		var legs []string
		for _, x := range c.Legs {
			legs = append(legs, x.CallID+map[bool]string{true: "!"}[x.Match])
		}
		out = append(out, strings.Join(legs, "+")+map[bool]string{false: "?"}[c.Certain])
	}
	return strings.Join(out, " ")
}

type leg struct {
	node           int
	id, dir        string
	from, to       string
	start, end     int64 // seconds after the first
	related        string
	result, peerIP string
	code           int
	mos            float64
}

func listServer(t *testing.T) (*client, func(...leg), *store.Store) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	eng, err := engine.New(db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAdmin(db, "first-run-secret", "First"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&Server{DB: db, Engine: eng, Web: fstest.MapFS{}}).Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, base: srv.URL + "/api", c: http.Client{Jar: jar}}
	c.do("POST", "/login", M{"username": "admin", "password": "first-run-secret"}, nil)
	for _, n := range []string{"one", "two"} {
		if code := c.do("POST", "/nodes", M{"customer_id": 1, "name": n, "platform": "asterisk"}, nil); code != 200 {
			t.Fatal(code)
		}
	}
	base := time.Now().Add(-50 * time.Minute).UnixMilli()
	add := func(l ...leg) {
		for _, x := range l {
			if x.peerIP == "" {
				x.peerIP = "203.0.113.9"
			}
			answer, reports := int64(0), 0
			if x.result == "" {
				x.result, x.code, answer = "completed", 200, base+x.start*1000
			}
			if x.mos > 0 {
				reports = 1
			}
			if _, err := db.Exec(`INSERT INTO calls(node_id,call_id,from_user,from_host,to_user,to_host,src,dst,peer_ip,direction,start,ring,answer,end,state,result,code,reason,ended_by,codec,user_agent,related_id,mos,jitter,loss,reports)
				VALUES(?,?,?,'',?,'',?,'10.0.0.1:5060',?,?,?,0,?,?,'ended',?,?,'','','','',?,?,0,0,?)`,
				x.node, x.id, x.from, x.to, x.peerIP+":5060", x.peerIP, x.dir, base+x.start*1000, answer, base+x.end*1000, x.result, x.code, x.related, x.mos, reports); err != nil {
				t.Fatal(err)
			}
		}
	}
	return c, add, db
}

func TestOneRowPerCall(t *testing.T) {
	c, add, _ := listServer(t)
	add(
		// The PBX says which legs belong together, also when they start late.
		leg{node: 1, id: "a", dir: "in", from: "13125550111", to: "12025550100", start: 0, end: 900},
		leg{node: 1, id: "a1", dir: "out", from: "13125550111", to: "2001", start: 1, end: 16, related: "a", result: "canceled", code: 487, peerIP: "10.0.0.51"},
		leg{node: 1, id: "a2", dir: "out", from: "13125550111", to: "2002", start: 600, end: 900, related: "a", peerIP: "10.0.0.52"},
		// Only the numbers and the time tell. Two people call the same number at the same moment.
		leg{node: 1, id: "b", dir: "in", from: "2003", to: "0013125550122", start: 1000, end: 1100},
		leg{node: 1, id: "c", dir: "in", from: "2004", to: "0013125550122", start: 1003, end: 1100},
		leg{node: 1, id: "b1", dir: "out", from: "12025550100", to: "13125550122", start: 1000, end: 1100, result: "failed", code: 503},
		leg{node: 1, id: "c1", dir: "out", from: "12025550100", to: "13125550122", start: 1003, end: 1100},
		// The first try was over before the second leg began, so it is not part of it.
		leg{node: 1, id: "d", dir: "in", from: "2005", to: "13125550133", start: 1200, end: 1205, result: "failed", code: 500},
		leg{node: 1, id: "e", dir: "out", from: "12025550100", to: "13125550133", start: 1210, end: 1220},
		// Another server had a call with the same numbers.
		leg{node: 2, id: "f", dir: "in", from: "2003", to: "13125550122", start: 1000, end: 1100},
		// The first leg was not recorded.
		leg{node: 1, id: "g1", dir: "out", from: "1", to: "2001", start: 1300, end: 1310, related: "gone"},
		leg{node: 1, id: "g2", dir: "out", from: "1", to: "2002", start: 1300, end: 1310, related: "gone"},
	)
	for q, want := range map[string]string{
		"":                      "g1!+g2! e d c!+c1!? f b!+b1!? a!+a1!+a2!",
		"node=2":                "f",
		"code=503":              "b+b1!?",
		"q=10.0.0.52":           "a+a1+a2!",
		"q=10.0.0.5":            "", // a whole address, not the start of one
		"q=10.0.0.":             "g1!+g2! e d c!+c1!? f b!+b1!? a!+a1!+a2!",
		"q=%2B1+(312)+555-0111": "a!+a1!+a2!",
		"q=a2":                  "a+a1+a2!",
		"last=30":               "",
	} {
		var l listed
		if code := c.do("GET", "/calls?"+q, nil, &l); code != 200 {
			t.Fatal(q, code)
		}
		if got := l.rows(); got != want && q != "last=30" {
			t.Errorf("%q:\n got %s\nwant %s", q, got, want)
		} else if q == "last=30" && (strings.Contains(got, "a!") || !strings.Contains(got, "g1!")) {
			t.Errorf("last half hour: %s", got)
		}
		if l.Week != !strings.HasPrefix(q, "last") {
			t.Errorf("%q: week is %v", q, l.Week)
		}
	}
	if code := c.do("GET", "/calls?last=x", nil, nil); code != 400 {
		t.Error(code)
	}
}

// Over all pages every matching leg shows up exactly once, whatever the calls look like.
func TestPagesLoseNothing(t *testing.T) {
	c, add, _ := listServer(t)
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(l ...string) string { return l[r.IntN(len(l))] }
	var legs []leg
	for i := range 700 {
		l := leg{node: 1 + r.IntN(2), id: fmt.Sprint("x", i), dir: pick("in", "in", "out", "out", "other"), from: pick("2001", "2002", "anonymous", "12025550100"),
			to: pick("13125550111", "3125550111", "2001", "500", ""), start: int64(r.IntN(1500))}
		l.end = l.start + int64(r.IntN(90))
		if i > 0 && r.IntN(3) == 0 {
			l.related = fmt.Sprint("x", r.IntN(700))
		}
		if r.IntN(3) == 0 {
			l.result, l.code = "failed", 503
		}
		legs = append(legs, l)
	}
	add(legs...)
	for _, q := range []string{"", "code=503", "node=1", "q=2001", "dir=out"} {
		seen, after, total := map[string]int{}, "", 0
		for page := 0; ; page++ {
			var l listed
			c.do("GET", "/calls?"+q+"&after="+url.QueryEscape(after), nil, &l)
			total = l.Summary.Attempts
			for _, x := range l.Calls {
				if len(x.Legs) == 0 {
					seen[x.CallID]++
				}
				for _, y := range x.Legs {
					if y.Match {
						seen[y.CallID]++
					}
				}
			}
			if after = l.Next; after == "" {
				break
			}
			if page > 50 {
				t.Fatal("the pages do not end")
			}
		}
		if len(seen) != total || total == 0 {
			t.Errorf("%q: %d legs shown of %d", q, len(seen), total)
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("%q: %s is shown %d times", q, id, n)
			}
		}
	}
}

func TestSearchText(t *testing.T) {
	for in, want := range map[string]struct {
		text string
		kind textKind
	}{
		" +1 (202) 555-0100 ": {"12025550100", aNumber}, "2001": {"2001", aNumber}, "10.0.0.1": {"10.0.0.1", anAddress}, "10.0": {"10.0", anAddress},
		"10.0.0.1:5060": {"10.0.0.1:5060", anAddress}, "2001:db8::1": {"2001:db8::1", anAddress}, "[2001:db8::1]": {"[2001:db8::1]", anAddress},
		"alice": {"alice", aCallID}, "2fd478a1-75e0-4f2b-bcdc-700a64bb3136": {"2fd478a1-75e0-4f2b-bcdc-700a64bb3136", aCallID},
		"4d7e1@203.0.113.7": {"4d7e1@203.0.113.7", aCallID}, "": {"", aCallID}, "()": {"()", aCallID},
	} {
		if text, kind := searchText(in); text != want.text || kind != want.kind {
			t.Errorf("%q: %q, %d", in, text, kind)
		}
	}
}

// Numbers stay hidden from accounts without traces, also in the second leg and the one search box.
func TestGroupedNumbersStayHidden(t *testing.T) {
	c, add, _ := listServer(t)
	add(leg{node: 1, id: "a", dir: "in", from: "13125550111", to: "12025550100", start: 0, end: 90},
		leg{node: 1, id: "a1", dir: "out", from: "13125550111", to: "2001", start: 1, end: 90, related: "a"})
	c.do("POST", "/users", M{"username": "viewer", "password": "watching-the-calls", "role": "viewer", "customer_id": 1, "traces": false}, nil)
	jar, _ := cookiejar.New(nil)
	v := &client{t: t, base: c.base, c: http.Client{Jar: jar}}
	v.do("POST", "/login", M{"username": "viewer", "password": "watching-the-calls"}, nil)
	var raw M
	if code := v.do("GET", "/calls", nil, &raw); code != 200 || strings.Contains(fmt.Sprint(raw), "13125550111") || !strings.Contains(fmt.Sprint(raw), "•") {
		t.Errorf("%d %v", code, raw)
	}
	for q, want := range map[string]int{"13125550111": 403, "555": 403, "10.0.0.1": 200, "a1": 200} {
		if code := v.do("GET", "/calls?q="+q, nil, nil); code != want {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestProblems(t *testing.T) {
	c, add, _ := listServer(t)
	type answer struct {
		Problems []struct {
			Kind, IP     string
			Code         int
			Count, Total int
		}
		Legs int
	}
	get := func() string {
		var a answer
		c.do("GET", "/problems", nil, &a)
		var out []string
		for _, p := range a.Problems {
			out = append(out, fmt.Sprintf("%s %s %d %d/%d", p.Kind, p.IP, p.Code, p.Count, p.Total))
		}
		return fmt.Sprint(a.Legs, " ", strings.Join(out, ", "))
	}
	n := 0
	many := func(count int, l leg) {
		for range count {
			n++
			l.id, l.start, l.end = fmt.Sprint("p", n), int64(n), int64(n+1)
			add(l)
		}
	}
	many(20, leg{node: 1, dir: "out", peerIP: "203.0.113.1", mos: 4.4})
	many(4, leg{node: 1, dir: "out", peerIP: "203.0.113.1", result: "failed", code: 503})
	if got := get(); got != "24 " {
		t.Errorf("a few failures: %s", got)
	}
	// The carrier's error goes back to the phones, which must not count as a second problem.
	many(8, leg{node: 1, dir: "out", peerIP: "203.0.113.1", result: "failed", code: 503})
	many(12, leg{node: 1, dir: "in", peerIP: "10.0.0.50", result: "failed", code: 503})
	many(6, leg{node: 2, dir: "in", peerIP: "203.0.113.2", result: "rejected", code: 403})
	many(5, leg{node: 2, dir: "in", peerIP: "203.0.113.3", mos: 2.9})
	if got, want := get(), "55 peer 203.0.113.1 503 12/32, server  403 6/11, audio 203.0.113.3 0 5/5"; got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}
