package api

import (
	"database/sql"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

func ok(w http.ResponseWriter) error { return reply(w, map[string]bool{"ok": true}) }

func conflict(err error, msg string) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint") {
		return bad(msg)
	}
	return err
}

var platforms = map[string]bool{"asterisk": true, "freepbx": true, "freeswitch": true, "kamailio": true, "opensips": true, "other": true}

func (s *Server) saveNode(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct {
		CustomerID int64  `json:"customer_id"`
		Name       string `json:"name"`
		Platform   string `json:"platform"`
		CaptureID  uint32 `json:"capture_id"`
		SourceIP   string `json:"source_ip"`
		SipIPs     string `json:"sip_ips"`
		MaxCalls   int64  `json:"max_calls"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	in.Name, in.SourceIP = strings.TrimSpace(in.Name), strings.TrimSpace(in.SourceIP)
	if in.Name == "" || len(in.Name) > 100 {
		return bad("Give the server a name.")
	}
	if !platforms[in.Platform] {
		return bad("Choose a platform.")
	}
	if in.MaxCalls < 0 {
		return bad("The call capacity cannot be negative.")
	}
	if in.SourceIP != "" {
		a, err := netip.ParseAddr(in.SourceIP)
		if err != nil {
			return bad("The sending address must be one IP address.")
		}
		in.SourceIP = a.Unmap().String()
	}
	var ips []string
	for _, f := range strings.FieldsFunc(in.SipIPs, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		a, err := netip.ParseAddr(f)
		if err != nil {
			return bad("“" + f + "” is not an IP address.")
		}
		ips = append(ips, a.Unmap().String())
	}
	sips := strings.Join(ips, ", ")

	id, key := pathID(r), ""
	if id == 0 {
		var n int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM customers WHERE id=?`, in.CustomerID).Scan(&n); err != nil || n == 0 {
			return bad("Choose a customer.")
		}
		key = Token()
		res, err := s.DB.Exec(`INSERT INTO nodes(customer_id,name,platform,key_hash,capture_id,source_ip,sip_ips,max_calls,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			in.CustomerID, in.Name, in.Platform, engine.HashKey(key), in.CaptureID, in.SourceIP, sips, in.MaxCalls, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
	} else {
		if n := s.Engine.Nodes()[id]; n == nil || n.Kind != "server" {
			return errNotFound
		}
		was := s.Engine.Nodes()[id]
		defer func() {
			// A server that became a proxy, or stopped being one, changes which record counts.
			if n := s.Engine.Nodes()[id]; n != nil && n.Proxy() != was.Proxy() {
				if err := s.Engine.Recount(n.CustomerID); err != nil {
					slog.Error("counting calls again", "err", err)
				}
			}
		}()
		if _, err := s.DB.Exec(`UPDATE nodes SET name=?, platform=?, capture_id=?, source_ip=?, sip_ips=?, max_calls=? WHERE id=?`,
			in.Name, in.Platform, in.CaptureID, in.SourceIP, sips, in.MaxCalls, id); err != nil {
			return err
		}
	}
	if err := s.Engine.Reload(); err != nil {
		return err
	}
	if err := s.record(r, u.Username, map[bool]string{true: "Added server", false: "Changed server"}[key != ""], in.Name); err != nil {
		return err
	}
	return reply(w, map[string]any{"id": id, "key": key})
}

func (s *Server) rotateKey(w http.ResponseWriter, r *http.Request, u *User) error {
	n := s.Engine.Nodes()[pathID(r)]
	if n == nil || n.Kind != "server" {
		return errNotFound
	}
	key := Token()
	if _, err := s.DB.Exec(`UPDATE nodes SET key_hash=? WHERE id=?`, engine.HashKey(key), n.ID); err != nil {
		return err
	}
	if err := s.Engine.Reload(); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Made a new server key", n.Name); err != nil {
		return err
	}
	return reply(w, map[string]any{"id": n.ID, "key": key})
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request, u *User) error {
	return s.removeNode(w, r, u, pathID(r), "Removed server")
}

func (s *Server) removeNode(w http.ResponseWriter, r *http.Request, u *User, id int64, action string) error {
	name := ""
	gone := s.Engine.Nodes()[id]
	if gone != nil {
		name = gone.Name
	}
	res, err := s.DB.Exec(`DELETE FROM nodes WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	if err := s.Engine.Reload(); err != nil {
		return err
	}
	if gone != nil && gone.Proxy() {
		if err := s.Engine.Recount(gone.CustomerID); err != nil {
			return err
		}
	}
	if err := s.record(r, u.Username, action, name); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) savePeers(w http.ResponseWriter, r *http.Request, _ *User) error {
	id := pathID(r)
	if s.Engine.Nodes()[id] == nil {
		return errNotFound
	}
	var in []peerView
	if err := decode(r, &in); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range in {
		a, err := netip.ParseAddr(strings.TrimSpace(in[i].IP))
		if err != nil {
			return bad("“" + in[i].IP + "” is not an IP address.")
		}
		in[i].IP, in[i].Name = a.Unmap().String(), strings.TrimSpace(in[i].Name)
		if in[i].Name == "" {
			return bad("Give " + in[i].IP + " a name.")
		}
		if seen[in[i].IP] {
			return bad(in[i].IP + " is listed twice.")
		}
		seen[in[i].IP] = true
	}
	err := s.DB.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM peers WHERE node_id=?`, id); err != nil {
			return err
		}
		for _, p := range in {
			if _, err := tx.Exec(`INSERT INTO peers(node_id,ip,name) VALUES(?,?,?)`, id, p.IP, p.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return ok(w)
}

type customer struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Servers int    `json:"servers"`
	Users   int    `json:"users"`
}

func (s *Server) customers(w http.ResponseWriter, r *http.Request, _ *User) error {
	l, err := store.All(s.DB, func(rs *sql.Rows, c *customer) error { return rs.Scan(&c.ID, &c.Name, &c.Servers, &c.Users) },
		`SELECT id, name, (SELECT COUNT(*) FROM nodes WHERE customer_id=c.id AND kind='server'),
		(SELECT COUNT(*) FROM users WHERE customer_id=c.id) FROM customers c ORDER BY name`)
	if err != nil {
		return err
	}
	return reply(w, l)
}

func (s *Server) addCustomer(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct{ Name string }
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" || len(in.Name) > 100 {
		return bad("Give the customer a name.")
	}
	res, err := s.DB.Exec(`INSERT INTO customers(name,created_at) VALUES(?,?)`, in.Name, time.Now().UnixMilli())
	if err != nil {
		return conflict(err, "There is already a customer with this name.")
	}
	id, _ := res.LastInsertId()
	if err := s.record(r, u.Username, "Added company", in.Name); err != nil {
		return err
	}
	return reply(w, map[string]int64{"id": id})
}

func (s *Server) deleteCustomer(w http.ResponseWriter, r *http.Request, u *User) error {
	id := pathID(r)
	var n int
	var name string
	s.DB.QueryRow(`SELECT name FROM customers WHERE id=?`, id).Scan(&name)
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM nodes WHERE customer_id=? AND kind='server'`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return bad("Remove this customer's servers first.")
	}
	if _, err := s.DB.Exec(`DELETE FROM customers WHERE id=?`, id); err != nil {
		return err
	}
	if err := s.Engine.Reload(); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Removed company and its users", name); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) users(w http.ResponseWriter, r *http.Request, _ *User) error {
	l, err := store.All(s.DB, func(rs *sql.Rows, u *User) error {
		return rs.Scan(&u.ID, &u.Username, &u.Role, &u.CustomerID, &u.Customer, &u.Traces, &u.TOTP)
	}, `SELECT u.id, u.username, u.role, u.customer_id, COALESCE(c.name,''), u.role='admin' OR u.traces, u.totp_secret<>'' FROM users u LEFT JOIN customers c ON c.id=u.customer_id ORDER BY u.username`)
	if err != nil {
		return err
	}
	return reply(w, l)
}

func (s *Server) addUser(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct {
		Username, Password, Role string
		CustomerID               *int64 `json:"customer_id"`
		Traces                   *bool
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || len(in.Username) > 100 {
		return bad("Give the user a name.")
	}
	switch in.Role {
	case "admin":
		in.CustomerID = nil
	case "viewer":
		if in.CustomerID == nil {
			return bad("Choose which customer this user belongs to.")
		}
	default:
		return bad("Choose a role.")
	}
	traces := in.Traces == nil || *in.Traces || in.Role == "admin"
	h, err := HashPassword(in.Username, in.Password)
	if err != nil {
		return bad(err.Error())
	}
	_, err = s.DB.Exec(`INSERT INTO users(username,pass_hash,role,customer_id,created_at,traces) VALUES(?,?,?,?,?,?)`,
		in.Username, h, in.Role, in.CustomerID, time.Now().UnixMilli(), traces)
	if err != nil {
		return conflict(err, "This username is taken.")
	}
	if err := s.record(r, u.Username, "Added user", in.Username+", "+access(in.Role, traces)); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, u *User) error {
	if pathID(r) == u.ID {
		return bad("You cannot remove your own account.")
	}
	var name string
	if err := s.DB.QueryRow(`SELECT username FROM users WHERE id=?`, pathID(r)).Scan(&name); err != nil {
		return errNotFound
	}
	if _, err := s.DB.Exec(`DELETE FROM users WHERE id=?`, pathID(r)); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Removed user", name); err != nil {
		return err
	}
	return ok(w)
}

func access(role string, traces bool) string {
	switch {
	case role == "admin":
		return "administrator"
	case traces:
		return "calls and traces"
	}
	return "figures only"
}

// updateUser sets a forgotten password or changes what a viewer may see.
func (s *Server) updateUser(w http.ResponseWriter, r *http.Request, u *User) error {
	var in struct {
		Password  string
		Traces    *bool
		ClearTOTP bool `json:"clear_totp"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	id := pathID(r)
	if id == u.ID {
		return bad("Change your own sign-in under Your password and Phone code.")
	}
	var name, role string
	if err := s.DB.QueryRow(`SELECT username, role FROM users WHERE id=?`, id).Scan(&name, &role); err != nil {
		return errNotFound
	}
	if in.Password != "" {
		h, err := HashPassword(name, in.Password)
		if err != nil {
			return bad(err.Error())
		}
		if err := s.DB.Tx(func(tx *sql.Tx) error {
			if _, err := tx.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, h, id); err != nil {
				return err
			}
			_, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
			return err
		}); err != nil {
			return err
		}
		if err := s.record(r, u.Username, "Set a new password for", name); err != nil {
			return err
		}
	}
	if in.ClearTOTP {
		if err := ClearTOTP(s.DB, id); err != nil {
			return err
		}
		if err := s.record(r, u.Username, "Turned off phone code of", name); err != nil {
			return err
		}
	}
	if in.Traces != nil && role == "viewer" {
		if _, err := s.DB.Exec(`UPDATE users SET traces=? WHERE id=?`, *in.Traces, id); err != nil {
			return err
		}
		if err := s.record(r, u.Username, "Changed access", name+", "+access(role, *in.Traces)); err != nil {
			return err
		}
	}
	return ok(w)
}

type rule struct {
	ID        int64   `json:"id"`
	NodeID    *int64  `json:"node_id"`
	Metric    string  `json:"metric"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Window    int     `json:"window_min"`
	MinCalls  int     `json:"min_calls"`
	Enabled   bool    `json:"enabled"`
	Webhook   string  `json:"webhook,omitempty"`
}

func scanRule(rs *sql.Rows, x *rule) error {
	return rs.Scan(&x.ID, &x.NodeID, &x.Metric, &x.Op, &x.Threshold, &x.Window, &x.MinCalls, &x.Enabled, &x.Webhook)
}

const ruleQuery = `SELECT id,node_id,metric,op,threshold,window_min,min_calls,enabled,webhook FROM alert_rules ORDER BY id`

func (s *Server) saveRule(w http.ResponseWriter, r *http.Request, u *User) error {
	var x rule
	if err := decode(r, &x); err != nil {
		return err
	}
	if _, ok := metricNames[x.Metric]; !ok {
		return bad("Choose what to watch.")
	}
	if x.Op != "<" && x.Op != ">" {
		return bad("Choose above or below.")
	}
	if x.Window < 1 || x.Window > 1440 {
		return bad("The time window must be 1 to 1440 minutes.")
	}
	if x.NodeID != nil {
		if n := s.Engine.Nodes()[*x.NodeID]; n == nil || n.Kind != "server" {
			return bad("Choose a server.")
		}
	}
	if x.Webhook != "" {
		if u, err := url.Parse(x.Webhook); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return bad("The webhook must be a full http or https address.")
		}
	}
	id := pathID(r)
	args := []any{x.NodeID, x.Metric, x.Op, x.Threshold, x.Window, x.MinCalls, x.Enabled, x.Webhook}
	if id == 0 {
		res, err := s.DB.Exec(`INSERT INTO alert_rules(node_id,metric,op,threshold,window_min,min_calls,enabled,webhook) VALUES(?,?,?,?,?,?,?,?)`, args...)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
	} else {
		res, err := s.DB.Exec(`UPDATE alert_rules SET node_id=?,metric=?,op=?,threshold=?,window_min=?,min_calls=?,enabled=?,webhook=? WHERE id=?`, append(args, id)...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNotFound
		}
	}
	if err := s.record(r, u.Username, "Saved alert rule", metricNames[x.Metric]+" "+x.Op+" "+strconv.FormatFloat(x.Threshold, 'f', -1, 64)); err != nil {
		return err
	}
	return reply(w, map[string]int64{"id": id})
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request, u *User) error {
	if _, err := s.DB.Exec(`DELETE FROM alert_rules WHERE id=?`, pathID(r)); err != nil {
		return err
	}
	if err := s.record(r, u.Username, "Removed alert rule", ""); err != nil {
		return err
	}
	return ok(w)
}
