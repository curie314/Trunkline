package api

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

const (
	cookieName  = "trunkline_session"
	sessionLife = 12 * time.Hour
)

type User struct {
	ID         int64  `json:"id"`
	Username   string `json:"username"`
	Role       string `json:"role"`
	CustomerID *int64 `json:"customer_id"`
	Customer   string `json:"customer"`
	Traces     bool   `json:"traces"` // may open traces and see whole numbers
	TOTP       bool   `json:"totp"`   // signs in with a phone code too
}

func Token() string {
	b := make([]byte, 24)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func HashPassword(user, p string) (string, error) {
	if len(p) < 10 || len(p) > 72 {
		return "", errors.New("Use a password of 10 to 72 characters.")
	}
	low, kinds := strings.ToLower(p), map[rune]bool{}
	for _, c := range low {
		kinds[c] = true
	}
	easy := len(kinds) < 5 || len(user) >= 4 && strings.Contains(low, strings.ToLower(user))
	for _, w := range []string{"password", "123456789", "qwerty", "asterisk", "trunkline"} {
		// A common word is fine inside something longer, not as most of it.
		easy = easy || strings.Contains(low, w) && len(p) < len(w)+6
	}
	if easy {
		return "", errors.New("This password is too easy to guess. Use several unrelated words or a random one.")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
	return string(h), err
}

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("no such user"), bcrypt.DefaultCost)

// throttle slows password guessing per address and per account.
type throttle struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

type limit struct {
	key string
	max int
}

// take counts an attempt before the password is checked, so attempts sent at
// the same moment cannot slip past the limit together.
func (t *throttle) take(ls ...limit) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.m) > 20000 {
		for k, v := range t.m {
			if time.Since(v[len(v)-1]) > 10*time.Minute {
				delete(t.m, k)
			}
		}
	}
	for _, l := range ls {
		keep := t.m[l.key][:0]
		for _, at := range t.m[l.key] {
			if time.Since(at) < 10*time.Minute {
				keep = append(keep, at)
			}
		}
		if len(keep) == 0 {
			delete(t.m, l.key)
		} else {
			t.m[l.key] = keep
		}
		if len(keep) >= l.max {
			return false
		}
	}
	for _, l := range ls {
		t.m[l.key] = append(t.m[l.key], time.Now())
	}
	return true
}

// undo takes back the count of an attempt that turned out right.
func (t *throttle) undo(ls ...limit) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, l := range ls {
		if v := t.m[l.key]; len(v) > 1 {
			t.m[l.key] = v[:len(v)-1]
		} else {
			delete(t.m, l.key)
		}
	}
}

// Checking a password is slow on purpose. A flood of sign-ins may not use
// every core and slow down capture.
var hashing = make(chan struct{}, max(1, runtime.NumCPU()/2))

func checkPassword(hash, p string) bool {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(p)) == nil
}

// network groups the addresses one person can switch between: an IPv6 user
// has a whole /64.
func network(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a = a.Unmap(); a.Is6() {
		p, _ := a.WithZone("").Prefix(64)
		return p.String()
	}
	return a.String()
}

func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if f := r.Header.Get("X-Forwarded-For"); f != "" {
			p := strings.Split(f, ",")
			return strings.TrimSpace(p[len(p)-1]) // the entry our own proxy added
		}
	}
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}

func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || s.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https"
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Username, Password, Code string }
	if err := decode(r, &in); err != nil {
		return err
	}
	from, name := network(s.clientIP(r)), strings.ToLower(in.Username)
	// The limit per account is much higher than the one per address, so an
	// outsider cannot easily lock the real user out.
	limits := []limit{{"ip:" + from, 20}, {"pair:" + from + " " + name, 10}, {"user:" + name, 100}}
	if !s.logins.take(limits...) {
		return errTries
	}
	var id int64
	var secret string
	user := "unknown account" // what was typed may be a password
	hash := string(dummyHash)
	err := s.DB.QueryRow(`SELECT id, username, pass_hash, totp_secret FROM users WHERE username=?`, in.Username).Scan(&id, &user, &hash, &secret)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !checkPassword(hash, in.Password) || id == 0 {
		if err := s.record(r, user, "Sign-in refused", ""); err != nil {
			return err
		}
		return &httpError{401, "Wrong username or password."}
	}
	how := ""
	if secret != "" {
		if in.Code == "" {
			s.logins.undo(limits...)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			return reply(w, map[string]any{"need_code": true, "error": "Enter the code from your authenticator app."})
		}
		ok, recovery, err := s.checkCode(id, secret, in.Code)
		if err != nil {
			return err
		}
		if !ok {
			if err := s.record(r, user, "Sign-in refused", "right password, wrong code"); err != nil {
				return err
			}
			return &httpError{401, "The code is wrong or was already used. Wait for the next one."}
		}
		if how = "with phone code"; recovery {
			how = "with a recovery code"
		}
	}
	s.logins.undo(limits...)
	if err := s.record(r, user, "Signed in", how); err != nil {
		return err
	}
	tok := Token()
	if _, err := s.DB.Exec(`INSERT INTO sessions VALUES(?,?,?)`, engine.HashKey(tok), id, time.Now().Add(sessionLife).UnixMilli()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, Secure: s.secure(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(sessionLife.Seconds())})
	return reply(w, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if u, err := s.user(r); err == nil {
		s.record(r, u.Username, "Signed out", "")
	}
	if c, err := r.Cookie(cookieName); err == nil {
		s.DB.Exec(`DELETE FROM sessions WHERE token_hash=?`, engine.HashKey(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, MaxAge: -1})
	return reply(w, map[string]bool{"ok": true})
}

func (s *Server) user(r *http.Request) (*User, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, errAuth
	}
	var u User
	err = s.DB.QueryRow(`SELECT u.id, u.username, u.role, u.customer_id, COALESCE(c.name,''), u.role='admin' OR u.traces, u.totp_secret<>'' FROM sessions s
		JOIN users u ON u.id=s.user_id LEFT JOIN customers c ON c.id=u.customer_id
		WHERE s.token_hash=? AND s.expires>?`, engine.HashKey(c.Value), time.Now().UnixMilli()).
		Scan(&u.ID, &u.Username, &u.Role, &u.CustomerID, &u.Customer, &u.Traces, &u.TOTP)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errAuth
	}
	return &u, err
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct{ Current, Password string }
	if err := decode(r, &in); err != nil {
		return err
	}
	tries := limit{"pw:" + u.Username, 10}
	if !s.logins.take(tries) {
		return errTries
	}
	var hash string
	if err := s.DB.QueryRow(`SELECT pass_hash FROM users WHERE id=?`, u.ID).Scan(&hash); err != nil {
		return err
	}
	if !checkPassword(hash, in.Current) {
		return bad("The current password is wrong.")
	}
	s.logins.undo(tries)
	nh, err := HashPassword(u.Username, in.Password)
	if err != nil {
		return bad(err.Error())
	}
	c, _ := r.Cookie(cookieName)
	err = s.DB.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, nh, u.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM sessions WHERE user_id=? AND token_hash<>?`, u.ID, engine.HashKey(c.Value))
		return err
	})
	if err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Changed own password", ""); err != nil {
		return err
	}
	return reply(w, map[string]bool{"ok": true})
}

// EnsureAdmin creates the first admin and returns its password, once.
func EnsureAdmin(db *store.Store, password, company string) (string, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin'`).Scan(&n); err != nil || n > 0 {
		return "", err
	}
	if password == "" {
		password = Token()[:16]
	}
	h, err := HashPassword("admin", password)
	if err != nil {
		return "", err
	}
	now := time.Now().UnixMilli()
	// Most installations watch one company, so the first one is ready to use.
	if company != "" {
		if _, err := db.Exec(`INSERT OR IGNORE INTO customers(name,created_at) VALUES(?,?)`, company, now); err != nil {
			return "", err
		}
	}
	_, err = db.Exec(`INSERT INTO users(username,pass_hash,role,created_at) VALUES('admin',?,'admin',?)`, h, now)
	return password, err
}
