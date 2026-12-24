package engine

import (
	"database/sql"
	"fmt"
	"net/netip"
	"slices"

	"trunkline/internal/store"
)

// sameLeg is how far apart, in milliseconds, two servers may record the start
// of one leg. It allows for clocks that differ and keeps reused Call-IDs apart.
const sameLeg = 3600_000

// site answers from the server list how servers relate.
type site struct{ e *Engine }

func (s site) IsProxy(node int64) bool {
	n := s.e.Nodes()[node]
	return n != nil && n.Kind == "server" && n.Proxy()
}

func (s site) Place(node int64, ip netip.Addr) Place {
	if ip.IsLoopback() {
		return PBX // a PBX on the same machine as the proxy
	}
	nodes, at := s.e.Nodes(), Outside
	me := nodes[node]
	if me == nil {
		return Outside
	}
	for id, n := range nodes {
		if id == node || n.CustomerID != me.CustomerID || n.Kind != "server" || !n.Local[ip] {
			continue
		}
		if !n.Proxy() {
			return PBX
		}
		at = Proxy
	}
	return at
}

func (s site) Proxies(node int64) []int64 {
	var out []int64
	nodes := s.e.Nodes()
	if me := nodes[node]; me != nil && me.Kind == "server" {
		for id, n := range nodes {
			if id != node && n.CustomerID == me.CustomerID && n.Kind == "server" && n.Proxy() {
				out = append(out, id)
			}
		}
	}
	return out
}

// Together returns all servers of the company a server belongs to. A capture
// file stands alone.
func (e *Engine) Together(node int64) []int64 {
	nodes := e.Nodes()
	me := nodes[node]
	if me == nil || me.Kind != "server" {
		return []int64{node}
	}
	var out []int64
	for id, n := range nodes {
		if n.CustomerID == me.CustomerID && n.Kind == "server" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// SameLeg is the condition for records of one leg, for a Call-ID and a start.
const SameLeg = `call_id=? AND ABS(start-?)<3600000` // sameLeg

// dupSQL marks the records of a leg that another record already counts for.
// The proxy counts, because it knows the real carrier and also sees the calls
// that never got further. Of several proxies, the one added first counts.
func (e *Engine) dupSQL(ids []int64) string {
	var proxies []int64
	nodes := e.Nodes()
	for _, id := range ids {
		if n := nodes[id]; n != nil && n.Proxy() {
			proxies = append(proxies, id)
		}
	}
	dup := fmt.Sprintf(`EXISTS(SELECT 1 FROM calls p WHERE %s AND p.call_id=calls.call_id AND p.id<>calls.id
		AND ABS(p.start-calls.start)<%d AND (NOT (%s) OR p.node_id<calls.node_id))`,
		store.In("p.node_id", proxies), sameLeg, store.In("calls.node_id", proxies))
	return `UPDATE calls SET dup=1-dup WHERE ` + store.In("node_id", ids) + ` AND dup<>` + dup
}

// countOnce keeps the marks right for the calls of a batch.
func (e *Engine) countOnce(tx *sql.Tx, b *batch) error {
	stmts := map[int64]*sql.Stmt{} // by company; nil when it has no proxy
	defer func() {
		for _, s := range stmts {
			if s != nil {
				s.Close()
			}
		}
	}()
	nodes := e.Nodes()
	for k := range b.calls {
		n := nodes[k.node]
		if n == nil {
			continue
		}
		s, ok := stmts[n.CustomerID]
		if !ok {
			ids := e.Together(k.node)
			if slices.ContainsFunc(ids, func(id int64) bool { return nodes[id] != nil && nodes[id].Proxy() }) {
				var err error
				if s, err = tx.Prepare(e.dupSQL(ids) + ` AND call_id=?`); err != nil {
					return err
				}
			}
			stmts[n.CustomerID] = s
		}
		if s != nil {
			if _, err := s.Exec(k.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// Recount sets all marks of a company again, after one of its proxies was
// removed or a server became one.
func (e *Engine) Recount(customer int64) error {
	for id, n := range e.Nodes() {
		if n.CustomerID == customer && n.Kind == "server" {
			_, err := e.DB.Exec(e.dupSQL(e.Together(id)))
			return err
		}
	}
	return nil
}
