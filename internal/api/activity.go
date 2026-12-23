package api

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"trunkline/internal/store"
)

// record notes who did something. Callers that show call data stop when it
// fails, so nothing is seen without a record.
func (s *Server) record(r *http.Request, user, action, detail string) error {
	return Record(s.DB, user, s.clientIP(r), action, detail)
}

// recordOnce skips a repeat within ten minutes, for pages that reload.
func (s *Server) recordOnce(r *http.Request, user, action, detail string) error {
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM activity WHERE ts>? AND username=? AND ip=? AND action=? AND detail=?`,
		time.Now().Add(-10*time.Minute).UnixMilli(), user, s.clientIP(r), action, short(detail)).Scan(&n); err != nil || n > 0 {
		return err
	}
	return s.record(r, user, action, detail)
}

func short(v string) string {
	if len(v) > 500 {
		v = strings.ToValidUTF8(v[:500], "")
	}
	return v
}

func Record(db *store.Store, user, ip, action, detail string) error {
	_, err := db.Exec(`INSERT INTO activity(ts,username,ip,action,detail) VALUES(?,?,?,?,?)`, time.Now().UnixMilli(), user, ip, action, short(detail))
	return err
}

type activity struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	User   string `json:"user"`
	IP     string `json:"ip"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

func (s *Server) activity(w http.ResponseWriter, r *http.Request, _ *User) error {
	where, args := "1", []any{}
	if v := strings.TrimSpace(r.URL.Query().Get("q")); v != "" {
		where = `(username LIKE ? ESCAPE '\' OR ip LIKE ? ESCAPE '\' OR action LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\')`
		args = append(args, contains(v), contains(v), contains(v), contains(v))
	}
	if v := r.URL.Query().Get("before"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return bad("The page marker is not valid.")
		}
		where, args = where+" AND id<?", append(args, id)
	}
	l, err := store.All(s.DB, func(rs *sql.Rows, a *activity) error {
		return rs.Scan(&a.ID, &a.TS, &a.User, &a.IP, &a.Action, &a.Detail)
	}, `SELECT id, ts, username, ip, action, detail FROM activity WHERE `+where+` ORDER BY id DESC LIMIT 51`, args...)
	if err != nil {
		return err
	}
	more := len(l) > 50
	if more {
		l = l[:50]
	}
	return reply(w, map[string]any{"items": l, "more": more})
}

// mask hides most of an outside number. Short ones are internal extensions.
func mask(n string) string {
	r := []rune(n)
	if len(r) <= 5 {
		return n
	}
	return string(r[:len(r)-5]) + "•••••"
}
