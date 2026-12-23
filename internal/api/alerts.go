package api

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"trunkline/internal/store"
)

var metricNames = map[string]string{
	"asr": "ASR (%)", "ner": "NER (%)", "acd": "ACD (seconds)", "pdd": "Post-dial delay (seconds)", "mos": "Voice quality (MOS)",
	"active": "Active calls", "capacity": "Call capacity used (%)", "cpu": "CPU (%)", "mem": "Memory (%)", "disk": "Disk (%)",
	"silent": "Minutes without data",
}

type alertEvent struct {
	ID        int64   `json:"id"`
	RuleID    int64   `json:"rule_id"`
	NodeID    int64   `json:"node_id"`
	Opened    int64   `json:"opened"`
	Closed    int64   `json:"closed"`
	Value     float64 `json:"value"`
	Metric    string  `json:"metric"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
}

func (s *Server) alerts(w http.ResponseWriter, r *http.Request, u *User) error {
	ids := []int64{}
	for id := range s.Engine.Nodes() {
		if s.canSee(u, id) != nil {
			ids = append(ids, id)
		}
	}
	events, err := store.All(s.DB, func(rs *sql.Rows, e *alertEvent) error {
		return rs.Scan(&e.ID, &e.RuleID, &e.NodeID, &e.Opened, &e.Closed, &e.Value, &e.Metric, &e.Op, &e.Threshold)
	}, `SELECT e.id,e.rule_id,e.node_id,e.opened,e.closed,e.value,r.metric,r.op,r.threshold FROM alert_events e
		JOIN alert_rules r ON r.id=e.rule_id WHERE `+store.In("e.node_id", ids)+` ORDER BY e.closed<>0, e.opened DESC LIMIT 200`)
	if err != nil {
		return err
	}
	rules := []rule{}
	if u.Role == "admin" {
		if rules, err = store.All(s.DB, scanRule, ruleQuery); err != nil {
			return err
		}
	}
	return reply(w, map[string]any{"events": events, "rules": rules})
}

// measure returns the current value of a rule's metric for one server.
// ok is false when there is not enough data to judge.
func (s *Server) measure(x *rule, node int64, active, maxCalls int, now int64) (v float64, ok bool) {
	from := now - int64(x.Window)*60000
	switch x.Metric {
	case "asr", "ner", "acd", "pdd", "mos":
		var k KPI
		if s.DB.QueryRow(`SELECT `+kpiCols+` FROM calls WHERE node_id=? AND start>=?`, node, from).Scan(k.dest()...) != nil {
			return 0, false
		}
		p := map[string]*float64{"asr": k.ASR, "ner": k.NER, "acd": k.ACD, "pdd": k.PDD, "mos": k.MOS}[x.Metric]
		if p == nil || k.Attempts < int64(x.MinCalls) {
			return 0, false
		}
		return *p, true
	case "active":
		return float64(active), true
	case "capacity":
		if maxCalls == 0 {
			return 0, false
		}
		return 100 * float64(active) / float64(maxCalls), true
	case "cpu", "mem", "disk":
		var p *float64
		if s.DB.QueryRow(`SELECT AVG(`+x.Metric+`) FROM metrics WHERE node_id=? AND ts>=?`, node, from).Scan(&p) != nil || p == nil {
			return 0, false
		}
		return *p, true
	case "silent":
		a, b := s.lastSeen(node)
		if last := max(a, b); last > 0 {
			return float64(now-last) / 60000, true
		}
	}
	return 0, false
}

// CheckAlerts evaluates every rule once.
func (s *Server) CheckAlerts(now time.Time) error {
	rules, err := store.All(s.DB, scanRule, ruleQuery)
	if err != nil {
		return err
	}
	active := map[int64]int{}
	for _, c := range s.Engine.Active() {
		active[c.NodeID]++
	}
	ms := now.UnixMilli()
	for i := range rules {
		x := &rules[i]
		for id, n := range s.Engine.Nodes() {
			if n.Kind != "server" || x.NodeID != nil && *x.NodeID != id {
				continue
			}
			var open int64
			s.DB.QueryRow(`SELECT COALESCE(MAX(id),0) FROM alert_events WHERE rule_id=? AND node_id=? AND closed=0`, x.ID, id).Scan(&open)
			v, ok := s.measure(x, id, active[id], n.MaxCalls, ms)
			hit := x.Enabled && ok && (x.Op == "<" && v < x.Threshold || x.Op == ">" && v > x.Threshold)
			switch {
			case hit && open == 0:
				if _, err := s.DB.Exec(`INSERT INTO alert_events(rule_id,node_id,opened,value) VALUES(?,?,?,?)`, x.ID, id, ms, v); err != nil {
					return err
				}
				s.notify(x, n.Name, "open", v)
			case !hit && open != 0 && (ok || !x.Enabled):
				if _, err := s.DB.Exec(`UPDATE alert_events SET closed=? WHERE id=?`, ms, open); err != nil {
					return err
				}
				s.notify(x, n.Name, "resolved", v)
			}
		}
	}
	return nil
}

var hookClient = &http.Client{Timeout: 10 * time.Second}

func (s *Server) notify(x *rule, server, state string, v float64) {
	if x.Webhook == "" {
		return
	}
	word := map[string]string{"<": "below", ">": "above"}[x.Op]
	text := fmt.Sprintf("%s: %s is %.1f (alert when %s %g)", server, metricNames[x.Metric], v, word, x.Threshold)
	if state == "resolved" {
		text = fmt.Sprintf("%s: %s is back to normal at %.1f", server, metricNames[x.Metric], v)
	}
	// "text" is what Slack and compatible webhooks show.
	body := jsonString(map[string]any{"text": text, "state": state, "server": server, "metric": x.Metric, "value": v, "threshold": x.Threshold})
	go func() {
		res, err := hookClient.Post(x.Webhook, "application/json", bytes.NewBufferString(body))
		if err != nil {
			slog.Warn("alert webhook failed", "rule", x.ID, "err", err)
			return
		}
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
		res.Body.Close()
		if res.StatusCode >= 300 {
			slog.Warn("alert webhook was refused", "rule", x.ID, "status", res.Status)
		}
	}()
}

func (s *Server) RunAlerts(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := s.CheckAlerts(now); err != nil {
				slog.Error("checking alerts", "err", err)
			}
		}
	}
}
