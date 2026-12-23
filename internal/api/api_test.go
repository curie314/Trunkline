package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/fstest"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/hep"
	"trunkline/internal/store"
)

type client struct {
	t    *testing.T
	base string
	c    http.Client
}

func (c *client) do(method, path string, body, out any) int {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	res, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("%s %s: %s", method, path, b)
		}
	}
	return res.StatusCode
}

type M = map[string]any

func sipMsg(first, id, method, tag string) []byte {
	return []byte(fmt.Sprintf("%s\r\nFrom: <sip:100@a>;tag=c\r\nTo: <sip:200@b>%s\r\nCall-ID: %s\r\nCSeq: 1 %s\r\n\r\n", first, tag, id, method))
}

func TestCompaniesAreSeparate(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/t ?x.db") // odd path on purpose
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
	s := &Server{DB: db, Engine: eng, Web: fstest.MapFS{"index.html": {Data: []byte("app")}}}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go eng.Run(ctx)

	login := func(u, p string) (*client, int) {
		jar, _ := cookiejar.New(nil)
		c := &client{t: t, base: srv.URL + "/api", c: http.Client{Jar: jar}}
		return c, c.do("POST", "/login", M{"username": u, "password": p}, nil)
	}
	if _, code := login("admin", "wrong-password"); code != 401 {
		t.Fatal(code)
	}
	admin, code := login("admin", "first-run-secret")
	if code != 200 {
		t.Fatal(code)
	}
	admin.do("POST", "/customers", M{"name": "Second"}, nil)
	keys := map[int]string{}
	for i := 1; i <= 2; i++ {
		var n struct{ Key string }
		if c := admin.do("POST", "/nodes", M{"customer_id": i, "name": fmt.Sprint("pbx", i), "platform": "asterisk"}, &n); c != 200 {
			t.Fatal(c)
		}
		keys[i] = n.Key
		if c := admin.do("POST", "/users", M{"username": fmt.Sprint("viewer", i), "password": "watching-the-calls", "role": "viewer", "customer_id": i}, nil); c != 200 {
			t.Fatal(c)
		}
		a, b := netip.MustParseAddrPort("203.0.113.1:5060"), netip.MustParseAddrPort("10.0.0.1:5060")
		var batch []byte
		for _, m := range [][]byte{sipMsg("INVITE sip:200@b SIP/2.0", "x", "INVITE", ""), sipMsg("SIP/2.0 200 OK", "x", "INVITE", ";tag=z"), sipMsg("BYE sip:200@b SIP/2.0", "x", "BYE", ";tag=z"),
			sipMsg("INVITE sip:200@b SIP/2.0", "still-up", "INVITE", "")} {
			p, _ := hep.Encode(&hep.Packet{Src: a, Dst: b, Proto: 17, Time: time.Now(), Type: hep.TypeSIP, Payload: m})
			batch = append(batch, p...)
		}
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		w.Write(batch)
		w.Close()
		for _, k := range []string{"wrong", keys[i]} {
			req, _ := http.NewRequest("POST", srv.URL+"/api/ingest/hep", bytes.NewReader(z.Bytes()))
			req.Header.Set("Authorization", "Bearer "+k)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 200, false: 401}[k == keys[i]]; res.StatusCode != want {
				t.Fatalf("ingest: %d, want %d", res.StatusCode, want)
			}
		}
	}
	var all struct {
		Calls []struct {
			ID   int64 `json:"id"`
			Node int64 `json:"node_id"`
		}
	}
	for range 50 {
		admin.do("GET", "/calls", nil, &all)
		if len(all.Calls) == 4 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(all.Calls) != 4 {
		t.Fatalf("admin sees %d calls", len(all.Calls))
	}

	v, code := login("viewer1", "watching-the-calls")
	if code != 200 {
		t.Fatal(code)
	}
	mine := all
	v.do("GET", "/calls", nil, &mine)
	if len(mine.Calls) != 2 || mine.Calls[0].Node != 1 {
		t.Fatalf("%+v", mine)
	}
	for _, c := range all.Calls {
		want := 200
		if c.Node != 1 {
			want = 404
		}
		for _, p := range []string{"/calls/%d", "/calls/%d/pcap"} {
			if got := v.do("GET", fmt.Sprintf(p, c.ID), nil, nil); got != want {
				t.Errorf(p+": %d, want %d", c.ID, got, want)
			}
		}
	}
	for _, p := range []string{"/calls?node=2", "/overview?node=2", "/live?node=2", "/queues?node=2", "/regs?node=2", "/nodes/2/metrics", "/regs/trace?node=2&call_id=x"} {
		if got := v.do("GET", p, nil, nil); got != 404 {
			t.Errorf("%s: %d", p, got)
		}
	}
	var live struct{ Total int }
	v.do("GET", "/live", nil, &live)
	if live.Total != 1 {
		t.Errorf("viewer sees %d live calls", live.Total)
	}
	var nodes []M
	v.do("GET", "/nodes", nil, &nodes)
	if len(nodes) != 1 {
		t.Errorf("viewer sees %d servers", len(nodes))
	}
	for _, x := range [][2]string{{"POST", "/nodes"}, {"PUT", "/nodes/1"}, {"DELETE", "/nodes/1"}, {"POST", "/nodes/1/key"}, {"PUT", "/nodes/1/peers"}, {"GET", "/users"}, {"POST", "/users"}, {"DELETE", "/users/1"},
		{"GET", "/customers"}, {"POST", "/customers"}, {"DELETE", "/customers/2"}, {"POST", "/rules"}, {"PUT", "/rules/1"}, {"DELETE", "/rules/1"}} {
		if got := v.do(x[0], x[1], M{}, nil); got != 403 {
			t.Errorf("viewer %s %s: %d", x[0], x[1], got)
		}
	}
	if got := v.do("DELETE", "/imports/1", nil, nil); got != 404 {
		t.Errorf("a server was removable as an import: %d", got)
	}
	anon := &client{t: t, base: srv.URL + "/api"}
	for _, p := range []string{"/me", "/calls", "/live", "/nodes", "/calls.csv", "/users"} {
		if got := anon.do("GET", p, nil, nil); got != 401 {
			t.Errorf("anonymous %s: %d", p, got)
		}
	}

	// A capture downloaded from one call opens again as a file.
	res, _ := v.c.Get(fmt.Sprintf("%s/calls/%d/pcap", v.base, mine.Calls[1].ID))
	capture, _ := io.ReadAll(res.Body)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fw, _ := mw.CreateFormFile("file", "../evil.pcap")
	fw.Write(capture)
	mw.Close()
	res, err = v.c.Post(v.base+"/import", mw.FormDataContentType(), &form)
	if err != nil {
		t.Fatal(err)
	}
	var im struct{ NodeID, Calls int64 }
	b, _ := io.ReadAll(res.Body)
	json.Unmarshal(bytes.ReplaceAll(b, []byte("node_id"), []byte("NodeID")), &im)
	if res.StatusCode != 200 || im.Calls != 1 {
		t.Fatalf("import: %d %s", res.StatusCode, b)
	}
	v.do("GET", "/calls", nil, &mine)
	if len(mine.Calls) != 2 {
		t.Error("imported calls leaked into the normal list")
	}
	v2, _ := login("viewer2", "watching-the-calls")
	if got := v2.do("DELETE", fmt.Sprintf("/imports/%d", im.NodeID), nil, nil); got != 404 {
		t.Errorf("another company removed an import: %d", got)
	}
	if got := v.do("DELETE", fmt.Sprintf("/imports/%d", im.NodeID), nil, nil); got != 200 {
		t.Errorf("own import: %d", got)
	}

	// Another site cannot act through the viewer's browser.
	req, _ := http.NewRequest("POST", v.base+"/logout", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if res, _ := v.c.Do(req); res.StatusCode != 403 {
		t.Errorf("cross-site request: %d", res.StatusCode)
	}
}

func TestCell(t *testing.T) {
	for in, want := range map[string]string{"+12025550144": "+12025550144", "=1+1": "'=1+1", "+1+cmd": "'+1+cmd", "@x": "'@x", "2001": "2001"} {
		if got := cell(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
