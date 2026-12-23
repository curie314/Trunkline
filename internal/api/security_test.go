package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"net/netip"
	"trunkline/internal/engine"
	"trunkline/internal/hep"
	"trunkline/internal/store"
)

func start(t *testing.T) (*Server, func(u, p string) (*client, int)) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(db, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAdmin(db, "first-run-secret", "First"); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: db, Engine: eng, Web: fstest.MapFS{"index.html": {Data: []byte("app")}}}
	srv := httptest.NewServer(s.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	t.Cleanup(func() { srv.Close(); cancel(); <-done; db.Close() })
	return s, func(u, p string) (*client, int) {
		jar, _ := cookiejar.New(nil)
		c := &client{t: t, base: srv.URL + "/api", c: http.Client{Jar: jar}}
		return c, c.do("POST", "/login", M{"username": u, "password": p}, nil)
	}
}

func TestFiguresOnlyAndActivity(t *testing.T) {
	s, login := start(t)
	admin, _ := login("admin", "first-run-secret")
	var n struct{ ID int64 }
	admin.do("POST", "/nodes", M{"customer_id": 1, "name": "pbx", "platform": "asterisk"}, &n)
	a, b := netip.MustParseAddrPort("203.0.113.1:5060"), netip.MustParseAddrPort("10.0.0.1:5060")
	s.Engine.Apply(n.ID, &hep.Packet{Src: a, Dst: b, Proto: 17, Time: time.Now(), Type: hep.TypeSIP, Payload: []byte(
		"INVITE sip:2001@b SIP/2.0\r\nFrom: <sip:+12025550144@a>;tag=c\r\nTo: <sip:2001@b>\r\nCall-ID: secret-call\r\nCSeq: 1 INVITE\r\n\r\n")}, time.Now())
	if err := s.Engine.Flush(); err != nil {
		t.Fatal(err)
	}
	for name, tr := range map[string]bool{"engineer": true, "supervisor": false} {
		if c := admin.do("POST", "/users", M{"username": name, "password": "watching-the-calls", "role": "viewer", "customer_id": 1, "traces": tr}, nil); c != 200 {
			t.Fatal(c)
		}
	}
	type page struct {
		Calls []struct {
			ID       int64
			FromUser string `json:"from_user"`
			ToUser   string `json:"to_user"`
		}
	}
	sup, _ := login("supervisor", "watching-the-calls")
	eng, _ := login("Engineer", "watching-the-calls")
	for _, path := range []string{"/calls", "/live"} {
		var p page
		if c := sup.do("GET", path, nil, &p); c != 200 || len(p.Calls) != 1 || p.Calls[0].FromUser != "+120255•••••" || p.Calls[0].ToUser != "2001" {
			t.Fatalf("%s: %d %+v", path, c, p)
		}
	}
	var p page
	eng.do("GET", "/calls", nil, &p)
	if p.Calls[0].FromUser != "+12025550144" {
		t.Fatal(p)
	}
	id := p.Calls[0].ID
	for _, path := range []string{fmt.Sprint("/calls/", id), fmt.Sprint("/calls/", id, "/pcap"), "/calls.csv", "/calls?number=374", "/calls?caller=3", "/calls?callee=2",
		fmt.Sprint("/regs/trace?node=", n.ID, "&call_id=secret-call"), "/activity", "/users"} {
		if c := sup.do("GET", path, nil, nil); c != 403 {
			t.Errorf("figures-only user got %d from %s", c, path)
		}
	}
	if c := eng.do("GET", "/activity", nil, nil); c != 403 {
		t.Error("a viewer read the activity record")
	}
	for range 2 {
		eng.do("GET", fmt.Sprint("/calls/", id), nil, nil)
	}
	eng.do("GET", fmt.Sprint("/calls/", id, "/pcap"), nil, nil)
	eng.do("GET", "/calls?number=1202555", nil, nil)
	eng.do("GET", "/calls.csv", nil, nil)
	login("engineer", "not the password")
	login("typed-my-password-here", "x")
	var act struct {
		Items []activity
	}
	admin.do("GET", "/activity", nil, &act)
	var got []string
	for _, x := range act.Items {
		if x.IP != "127.0.0.1" {
			t.Error(x)
		}
		got = append(got, x.User+": "+x.Action)
		if x.Action == "Viewed call trace" && (!strings.Contains(x.Detail, "+12025550144 → 2001 on pbx") || !strings.Contains(x.Detail, "secret-call")) {
			t.Error(x.Detail)
		}
	}
	want := "unknown account: Sign-in refused|engineer: Sign-in refused|engineer: Exported calls to CSV|engineer: Searched calls|engineer: Downloaded pcap|engineer: Viewed call trace|engineer: Signed in|supervisor: Signed in"
	if g := strings.Join(got, "|"); !strings.HasPrefix(g, want) {
		t.Errorf("activity:\n%s\nwant\n%s", g, want)
	}

	// An admin can set a forgotten password, which ends that user's sessions.
	var us []User
	admin.do("GET", "/users", nil, &us)
	for _, u := range us {
		if u.Username == "supervisor" {
			if c := admin.do("PUT", fmt.Sprint("/users/", u.ID), M{"password": "another-long-one", "traces": true}, nil); c != 200 {
				t.Fatal(c)
			}
		}
		if u.Username == "admin" {
			if c := admin.do("PUT", fmt.Sprint("/users/", u.ID), M{"password": "another-long-one"}, nil); c != 400 {
				t.Errorf("own password without the current one: %d", c)
			}
		}
	}
	if c := sup.do("GET", "/me", nil, nil); c != 401 {
		t.Errorf("old session still works: %d", c)
	}
	sup, c := login("supervisor", "another-long-one")
	if c != 200 || sup.do("GET", fmt.Sprint("/calls/", id), nil, nil) != 200 {
		t.Error("access was not changed")
	}
}

func TestSignInLimits(t *testing.T) {
	_, login := start(t)
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for range 30 { // all at once
		wg.Go(func() {
			_, c := login("admin", "guess")
			mu.Lock()
			codes[c]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[401] != 10 || codes[429] != 20 {
		t.Error(codes)
	}
	if _, c := login("ADMIN", "first-run-secret"); c != 429 {
		t.Errorf("the same address got in: %d", c)
	}
	if network("2001:db8:1:2:3::4") != network("2001:db8:1:2:ffff::9") || network("::ffff:192.0.2.1") != "192.0.2.1" || network("192.0.2.1") == network("192.0.2.2") {
		t.Error("network")
	}
}

func TestPasswords(t *testing.T) {
	for _, p := range []string{"short", "aaaaaaaaaaaaaaa", "password12345", "my-engineer-login", "1234567890"} {
		if _, err := HashPassword("engineer", p); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
	for _, p := range []string{"correct horse battery", "f3a9c0d1e2b4a5968", "my asterisk box in the attic"} {
		if _, err := HashPassword("engineer", p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
}

// Behind a proxy an agent sees the proxy's certificate, not ours.
func TestFingerprintBehindProxy(t *testing.T) {
	s := &Server{Pin: "abc"}
	r := httptest.NewRequest("GET", "/api/me", nil)
	if s.pinFor(r) != "abc" {
		t.Error("direct")
	}
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	if s.pinFor(r) != "" {
		t.Error("through a proxy")
	}
}
