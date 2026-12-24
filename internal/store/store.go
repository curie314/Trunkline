// Package store keeps everything in one SQLite database.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	w *sql.DB // single writer
	r *sql.DB // readers
}

const schema = `
CREATE TABLE IF NOT EXISTS customers(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS users(
  id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE, pass_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK(role IN ('admin','viewer')),
  customer_id INTEGER REFERENCES customers(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL, traces INTEGER NOT NULL DEFAULT 1,
  totp_secret TEXT NOT NULL DEFAULT '', totp_new TEXT NOT NULL DEFAULT '', totp_last INTEGER NOT NULL DEFAULT 0,
  CHECK(role='admin' OR customer_id IS NOT NULL));
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS recovery_codes(
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, code_hash TEXT NOT NULL,
  PRIMARY KEY(user_id, code_hash)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS nodes(
  id INTEGER PRIMARY KEY, customer_id INTEGER NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
  name TEXT NOT NULL, platform TEXT NOT NULL DEFAULT 'other',
  kind TEXT NOT NULL DEFAULT 'server' CHECK(kind IN ('server','import')),
  key_hash TEXT NOT NULL UNIQUE, capture_id INTEGER NOT NULL DEFAULT 0,
  source_ip TEXT NOT NULL DEFAULT '', sip_ips TEXT NOT NULL DEFAULT '',
  max_calls INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS peers(
  id INTEGER PRIMARY KEY, node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  ip TEXT NOT NULL, name TEXT NOT NULL, UNIQUE(node_id, ip));
CREATE TABLE IF NOT EXISTS calls(
  id INTEGER PRIMARY KEY, node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  call_id TEXT NOT NULL, from_user TEXT NOT NULL, from_host TEXT NOT NULL,
  to_user TEXT NOT NULL, to_host TEXT NOT NULL, src TEXT NOT NULL, dst TEXT NOT NULL,
  peer_ip TEXT NOT NULL, direction TEXT NOT NULL,
  start INTEGER NOT NULL, ring INTEGER NOT NULL, answer INTEGER NOT NULL, end INTEGER NOT NULL,
  state TEXT NOT NULL, result TEXT NOT NULL, code INTEGER NOT NULL, reason TEXT NOT NULL,
  ended_by TEXT NOT NULL, codec TEXT NOT NULL, user_agent TEXT NOT NULL, related_id TEXT NOT NULL,
  mos REAL NOT NULL, jitter REAL NOT NULL, loss REAL NOT NULL, reports INTEGER NOT NULL,
  dup INTEGER NOT NULL DEFAULT 0, -- 1 when a proxy in front recorded the same leg, and that one counts
  UNIQUE(node_id, call_id));
CREATE INDEX IF NOT EXISTS calls_start ON calls(start);
CREATE INDEX IF NOT EXISTS calls_related ON calls(node_id, related_id);
CREATE INDEX IF NOT EXISTS calls_open ON calls(state) WHERE state <> 'ended';
CREATE TABLE IF NOT EXISTS messages(
  id INTEGER PRIMARY KEY, node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  call_id TEXT NOT NULL, ts INTEGER NOT NULL, src TEXT NOT NULL, dst TEXT NOT NULL,
  proto INTEGER NOT NULL, raw TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS messages_call ON messages(node_id, call_id, ts);
CREATE INDEX IF NOT EXISTS messages_ts ON messages(ts);
CREATE TABLE IF NOT EXISTS quality(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, call_id TEXT NOT NULL,
  ts INTEGER NOT NULL, src TEXT NOT NULL, dst TEXT NOT NULL,
  jitter REAL NOT NULL, loss REAL NOT NULL, mos REAL NOT NULL);
CREATE INDEX IF NOT EXISTS quality_call ON quality(node_id, call_id, ts);
CREATE INDEX IF NOT EXISTS quality_ts ON quality(ts);
CREATE TABLE IF NOT EXISTS samples(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, ts INTEGER NOT NULL,
  calls_in INTEGER NOT NULL, calls_out INTEGER NOT NULL, calls_other INTEGER NOT NULL,
  PRIMARY KEY(node_id, ts)) WITHOUT ROWID;
-- The part of samples that a proxy in front counts already.
CREATE TABLE IF NOT EXISTS samples_dup(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, ts INTEGER NOT NULL,
  calls_in INTEGER NOT NULL, calls_out INTEGER NOT NULL, calls_other INTEGER NOT NULL,
  PRIMARY KEY(node_id, ts)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS metrics(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, ts INTEGER NOT NULL,
  cpu REAL NOT NULL, load1 REAL NOT NULL, mem REAL NOT NULL, disk REAL NOT NULL,
  rx REAL NOT NULL, tx REAL NOT NULL, cores INTEGER NOT NULL, uptime INTEGER NOT NULL,
  PRIMARY KEY(node_id, ts)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS queues(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, name TEXT NOT NULL,
  ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(node_id, name)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS regs(
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, aor TEXT NOT NULL,
  contact TEXT NOT NULL, user_agent TEXT NOT NULL, src TEXT NOT NULL,
  ts INTEGER NOT NULL, expires INTEGER NOT NULL, code INTEGER NOT NULL, reason TEXT NOT NULL,
  call_id TEXT NOT NULL, PRIMARY KEY(node_id, aor)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS alert_rules(
  id INTEGER PRIMARY KEY, node_id INTEGER REFERENCES nodes(id) ON DELETE CASCADE,
  metric TEXT NOT NULL, op TEXT NOT NULL CHECK(op IN ('<','>')), threshold REAL NOT NULL,
  window_min INTEGER NOT NULL, min_calls INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1, webhook TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS alert_events(
  id INTEGER PRIMARY KEY, rule_id INTEGER NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
  node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  opened INTEGER NOT NULL, closed INTEGER NOT NULL DEFAULT 0, value REAL NOT NULL);
-- Who did what. It keeps names, not ids, so removing a user keeps their history.
CREATE TABLE IF NOT EXISTS activity(
  id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, username TEXT NOT NULL, ip TEXT NOT NULL,
  action TEXT NOT NULL, detail TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS activity_ts ON activity(ts);
CREATE INDEX IF NOT EXISTS alert_events_time ON alert_events(opened);
`

// callStats holds every column the statistics read, so they never touch the
// table itself.
const callStats = `CREATE INDEX IF NOT EXISTS calls_stats2 ON calls(node_id, start, dup, direction, answer, end, ring, state, result, code, reports, mos, peer_ip, reason);
DROP INDEX IF EXISTS calls_stats`

func Open(path string) (*Store, error) {
	dsn := func(extra string) string {
		q := url.Values{}
		for _, p := range []string{"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(1)", "cache_size(-32000)"} {
			q.Add("_pragma", p)
		}
		return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode() + extra
	}
	w, err := sql.Open("sqlite", dsn("&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(schema); err != nil {
		w.Close()
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	// Columns that databases of earlier versions lack.
	for _, c := range []struct{ table, name, def string }{
		{"calls", "dup", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "traces", "INTEGER NOT NULL DEFAULT 1"}, {"users", "totp_secret", "TEXT NOT NULL DEFAULT ''"},
		{"users", "totp_new", "TEXT NOT NULL DEFAULT ''"}, {"users", "totp_last", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var has int
		err := w.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.name).Scan(&has)
		if err == nil && has == 0 {
			_, err = w.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.name + ` ` + c.def)
		}
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("upgrading %s: %w", path, err)
		}
	}
	if _, err := w.Exec(callStats); err != nil {
		w.Close()
		return nil, fmt.Errorf("upgrading %s: %w", path, err)
	}
	r, err := sql.Open("sqlite", dsn("&_pragma=query_only(1)"))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(8)
	return &Store{w, r}, nil
}

func (s *Store) Close() error {
	s.r.Close()
	return s.w.Close()
}

// Exec runs a single write.
func (s *Store) Exec(q string, args ...any) (sql.Result, error) { return s.w.Exec(q, args...) }

// Query and QueryRow read from the reader pool.
func (s *Store) Query(q string, args ...any) (*sql.Rows, error) { return s.r.Query(q, args...) }
func (s *Store) QueryRow(q string, args ...any) *sql.Row        { return s.r.QueryRow(q, args...) }

// Tx runs fn in one write transaction.
func (s *Store) Tx(fn func(*sql.Tx) error) error {
	tx, err := s.w.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// All collects rows with a scan function.
func All[T any](s *Store, scan func(*sql.Rows, *T) error, q string, args ...any) ([]T, error) {
	rows, err := s.r.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// In builds "col IN (...)" from trusted integer ids. No ids matches nothing.
func In(col string, ids []int64) string {
	if len(ids) == 0 {
		return "0"
	}
	var b strings.Builder
	b.WriteString(col + " IN (")
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%d", id)
	}
	return b.String() + ")"
}

// Purge deletes data past its retention in small steps, so capture never
// waits long for the writer.
func (s *Store) Purge(ctx context.Context, now time.Time, traces, cdrs, activity time.Duration) error {
	type job struct {
		table, col, key string
		before          int64
	}
	jobs := []job{
		{"messages", "ts", "id", now.Add(-traces).UnixMicro()},
		{"quality", "ts", "rowid", now.Add(-traces).UnixMilli()},
		{"calls", "start", "id", now.Add(-cdrs).UnixMilli()},
		{"alert_events", "opened", "id", now.Add(-cdrs).UnixMilli()},
		{"activity", "ts", "id", now.Add(-activity).UnixMilli()},
	}
	for _, j := range jobs {
		for ctx.Err() == nil {
			res, err := s.w.Exec(fmt.Sprintf(`DELETE FROM %s WHERE %s IN (SELECT %s FROM %s WHERE %s < ? LIMIT 5000)`,
				j.table, j.key, j.key, j.table, j.col), j.before)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n < 5000 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for _, t := range []string{"samples", "samples_dup", "metrics"} {
		if _, err := s.w.Exec(`DELETE FROM `+t+` WHERE ts < ?`, now.Add(-cdrs).UnixMilli()); err != nil {
			return err
		}
	}
	_, err := s.w.Exec(`DELETE FROM sessions WHERE expires < ?`, now.UnixMilli())
	return err
}
