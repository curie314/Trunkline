// Package api serves the web interface and its JSON API.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

type Server struct {
	DB          *store.Store
	Engine      *engine.Engine
	Web         fs.FS
	TrustProxy  bool
	Demo        bool
	HEPPort     string
	Version     string
	Pin         string // fingerprint of a self-signed certificate, for agents
	RequireTOTP bool   // every user must set up a phone code
	LocalOnly   bool   // listens on this machine only
	Docker      bool   // started by compose.yaml, so it is set up through .env
	logins      throttle
	recent      cache
	imports     chan struct{}
	queueErrs   sync.Map // server id to the agent's last problem reading queues
}

type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

var (
	errTries    = &httpError{429, "Too many attempts. Try again in 10 minutes."}
	errAuth     = &httpError{401, "Sign in to continue."}
	errNotFound = &httpError{404, "Not found."}
	errTraces   = &httpError{403, "Your account shows figures only. An administrator can allow traces and whole numbers."}
	errAdmin    = &httpError{403, "Only an administrator can do this."}
)

func bad(msg string) error { return &httpError{400, msg} }

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := d.Decode(v); err != nil {
		return bad("The request could not be read.")
	}
	return nil
}

func reply(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

type handler func(http.ResponseWriter, *http.Request) error
type userHandler func(http.ResponseWriter, *http.Request, *User) error

func wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		err := h(w, r)
		if err == nil {
			return
		}
		var he *httpError
		if !errors.As(err, &he) {
			slog.Error("request failed", "path", r.URL.Path, "err", err)
			he = &httpError{500, "Something went wrong on the server. The details are in its log."}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(he.code)
		json.NewEncoder(w).Encode(map[string]string{"error": he.msg})
	}
}

func (s *Server) auth(h userHandler) http.HandlerFunc {
	return wrap(func(w http.ResponseWriter, r *http.Request) error {
		u, err := s.user(r)
		if err != nil {
			return err
		}
		if s.RequireTOTP && !u.TOTP && !enrolling[r.URL.Path] {
			return &httpError{403, "Set up a phone code first."}
		}
		return h(w, r, u)
	})
}

// pinFor returns the fingerprint for the agent command. An agent that takes
// the same way as this request through a proxy sees the proxy's certificate,
// so the fingerprint of our own would make it refuse the connection.
func (s *Server) pinFor(r *http.Request) string {
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded", "X-Real-Ip", "Via"} {
		if r.Header.Get(h) != "" {
			return ""
		}
	}
	return s.Pin
}

// enrolling lists what works before a required phone code is set up.
var enrolling = map[string]bool{"/api/me": true, "/api/password": true, "/api/totp/start": true, "/api/totp/enable": true}

// traces guards what shows whole phone numbers and SIP messages.
func (s *Server) traces(h userHandler) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request, u *User) error {
		if !u.Traces {
			return errTraces
		}
		return h(w, r, u)
	})
}

func (s *Server) admin(h userHandler) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request, u *User) error {
		if u.Role != "admin" {
			return errAdmin
		}
		return h(w, r, u)
	})
}

func (s *Server) Handler() http.Handler {
	s.logins.m = map[string][]time.Time{}
	s.imports = make(chan struct{}, 2)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/login", wrap(s.login))
	m.HandleFunc("POST /api/logout", wrap(s.logout))
	m.HandleFunc("POST /api/ingest/metrics", wrap(s.ingestMetrics))
	m.HandleFunc("POST /api/ingest/hep", wrap(s.ingestHEP))
	m.HandleFunc("GET /api/me", s.auth(func(w http.ResponseWriter, r *http.Request, u *User) error {
		return reply(w, map[string]any{"user": u, "demo": s.Demo, "hep_port": s.HEPPort, "pin": s.pinFor(r), "local_only": s.LocalOnly, "docker": s.Docker, "must_enroll": s.RequireTOTP && !u.TOTP, "version": s.Version})
	}))
	m.HandleFunc("POST /api/password", s.auth(s.changePassword))
	m.HandleFunc("POST /api/totp/start", s.auth(s.totpStart))
	m.HandleFunc("POST /api/totp/enable", s.auth(s.totpEnable))
	m.HandleFunc("POST /api/totp/disable", s.auth(s.totpDisable))
	m.HandleFunc("GET /api/overview", s.auth(s.overview))
	m.HandleFunc("GET /api/live", s.auth(s.live))
	m.HandleFunc("GET /api/problems", s.auth(s.problems))
	m.HandleFunc("GET /api/calls", s.auth(s.calls))
	m.HandleFunc("GET /api/calls.csv", s.traces(s.callsCSV))
	m.HandleFunc("GET /api/calls/{id}", s.traces(s.call))
	m.HandleFunc("GET /api/calls/{id}/pcap", s.traces(s.callPcap))
	m.HandleFunc("GET /api/queues", s.auth(s.queues))
	m.HandleFunc("GET /api/regs", s.auth(s.regs))
	m.HandleFunc("GET /api/regs/trace", s.traces(s.regTrace))
	m.HandleFunc("GET /api/nodes", s.auth(s.nodes))
	m.HandleFunc("GET /api/nodes/{id}/metrics", s.auth(s.nodeMetrics))
	m.HandleFunc("GET /api/alerts", s.auth(s.alerts))
	m.HandleFunc("POST /api/import", s.traces(s.importPcap))
	m.HandleFunc("DELETE /api/imports/{id}", s.traces(s.deleteImport))

	m.HandleFunc("POST /api/nodes", s.admin(s.saveNode))
	m.HandleFunc("PUT /api/nodes/{id}", s.admin(s.saveNode))
	m.HandleFunc("POST /api/nodes/{id}/key", s.admin(s.rotateKey))
	m.HandleFunc("DELETE /api/nodes/{id}", s.admin(s.deleteNode))
	m.HandleFunc("PUT /api/nodes/{id}/peers", s.admin(s.savePeers))
	m.HandleFunc("GET /api/customers", s.admin(s.customers))
	m.HandleFunc("POST /api/customers", s.admin(s.addCustomer))
	m.HandleFunc("DELETE /api/customers/{id}", s.admin(s.deleteCustomer))
	m.HandleFunc("GET /api/users", s.admin(s.users))
	m.HandleFunc("POST /api/users", s.admin(s.addUser))
	m.HandleFunc("PUT /api/users/{id}", s.admin(s.updateUser))
	m.HandleFunc("GET /api/activity", s.admin(s.activity))
	m.HandleFunc("DELETE /api/users/{id}", s.admin(s.deleteUser))
	m.HandleFunc("POST /api/rules", s.admin(s.saveRule))
	m.HandleFunc("PUT /api/rules/{id}", s.admin(s.saveRule))
	m.HandleFunc("DELETE /api/rules/{id}", s.admin(s.deleteRule))
	m.HandleFunc("/api/", wrap(func(http.ResponseWriter, *http.Request) error { return errNotFound }))
	m.HandleFunc("/", s.static)

	csrf := http.NewCrossOriginProtection()
	// Agents authenticate with a key, not a cookie.
	csrf.AddInsecureBypassPattern("POST /api/ingest/metrics")
	csrf.AddInsecureBypassPattern("POST /api/ingest/hep")
	h := csrf.Handler(m)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		if r.Method != "GET" && r.URL.Path != "/api/import" {
			// A body that trickles in may not hold a connection for long.
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	b, err := fs.ReadFile(s.Web, p)
	if err != nil {
		p = "index.html" // client-side routes
		if b, err = fs.ReadFile(s.Web, p); err != nil {
			http.Error(w, "The web interface was not built into this program.", 500)
			return
		}
	}
	if strings.HasPrefix(p, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, p, time.Time{}, bytes.NewReader(b))
}

// scope returns the servers a user may see, narrowed by ?node=.
func (s *Server) scope(r *http.Request, u *User, imports bool) ([]int64, error) {
	want, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64)
	ids := []int64{}
	for id, n := range s.Engine.Nodes() {
		if u.Role != "admin" && (u.CustomerID == nil || n.CustomerID != *u.CustomerID) {
			continue
		}
		if want != 0 && id != want {
			continue
		}
		// Imported captures never mix with live figures; pick one to search it.
		if n.Kind == "import" && (!imports || want == 0) {
			continue
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if want != 0 && len(ids) == 0 {
		return nil, errNotFound
	}
	return ids, nil
}

// once leaves out what another server counts already, when several servers are
// looked at together. A single server shows all it handled.
func once(r *http.Request) string {
	if n, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64); n != 0 {
		return ""
	}
	return " AND dup=0"
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *Server) canSee(u *User, node int64) *engine.Node {
	n := s.Engine.Nodes()[node]
	if n == nil || u.Role != "admin" && (u.CustomerID == nil || *u.CustomerID != n.CustomerID) {
		return nil
	}
	return n
}
