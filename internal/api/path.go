package api

import (
	"slices"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

// callPath is everything known about one call on its way through the servers.
type callPath struct {
	twins   []engine.Call // the same leg, as other servers recorded it
	related []engine.Call // the other legs, one record each
	certain bool          // the servers say which legs belong together
	legs    []string      // Call-IDs, this leg first
	nodes   []int64       // servers with a record; the first one sets the clock
}

// maxLegs bounds the walk from server to server.
const maxLegs = 12

// path follows a call. A proxy keeps the Call-ID, so the same leg is found on
// the next server by it. A PBX starts a new leg, which related finds.
func (s *Server) path(c *engine.Call) (*callPath, error) {
	p := &callPath{certain: true, legs: []string{c.CallID}}
	nodes := s.Engine.Nodes()
	isProxy := func(id int64) bool { return nodes[id] != nil && nodes[id].Proxy() }
	twins, err := s.twins(c)
	if err != nil {
		return nil, err
	}
	p.twins = twins
	see := func(l ...engine.Call) {
		for _, x := range l {
			if !slices.Contains(p.nodes, x.NodeID) {
				p.nodes = append(p.nodes, x.NodeID)
			}
		}
	}
	see(*c)
	see(twins...)
	todo := []engine.Call{}
	for _, x := range append([]engine.Call{*c}, twins...) {
		if !isProxy(x.NodeID) {
			todo = append(todo, x)
		}
	}
	if len(todo) == 0 {
		todo = append(todo, *c) // only proxies are connected
	}
	for len(todo) > 0 && len(p.legs) < maxLegs {
		x := todo[0]
		todo = todo[1:]
		rel, certain, err := s.related(&x)
		if err != nil {
			return nil, err
		}
		for _, r := range rel {
			if slices.Contains(p.legs, r.CallID) {
				continue
			}
			p.legs = append(p.legs, r.CallID)
			p.certain = p.certain && certain
			tw, err := s.twins(&r)
			if err != nil {
				return nil, err
			}
			see(r)
			see(tw...)
			show := r
			for _, t := range tw {
				if t.NodeID == c.NodeID {
					show = t
				}
				// The leg goes on to another PBX, which may start one more.
				if !isProxy(t.NodeID) {
					todo = append(todo, t)
				}
			}
			p.related = append(p.related, show)
		}
	}
	slices.SortStableFunc(p.related, func(a, b engine.Call) int { return int(a.Start - b.Start) })
	// A proxy stands between the others and times messages more finely than
	// Asterisk, so the trace is laid out along its record.
	slices.SortStableFunc(p.nodes, func(a, b int64) int {
		switch x, y := isProxy(a), isProxy(b); {
		case x == y:
			return 0
		case x:
			return -1
		}
		return 1
	})
	return p, nil
}

// twins returns the records of the same leg on the company's other servers.
func (s *Server) twins(c *engine.Call) ([]engine.Call, error) {
	ids := slices.DeleteFunc(s.Engine.Together(c.NodeID), func(id int64) bool { return id == c.NodeID })
	return store.All(s.DB, engine.ScanCall, `SELECT `+engine.CallCols+` FROM calls WHERE `+store.In("node_id", ids)+` AND `+engine.SameLeg+` ORDER BY node_id`,
		c.CallID, c.Start)
}

// trace returns the messages of the path in order, each one once.
func (s *Server) trace(p *callPath, related bool) ([]engine.Message, error) {
	legs := p.legs
	if !related {
		legs = legs[:1]
	}
	var lists []engine.Record
	for _, n := range p.nodes {
		l, err := s.messages(n, legs)
		if err != nil {
			return nil, err
		}
		x := engine.Record{Messages: l}
		if node := s.Engine.Nodes()[n]; node != nil {
			x.Local = node.Local
		}
		lists = append(lists, x)
	}
	return engine.Merge(lists), nil
}

// also adds the other servers that recorded each leg of a list.
func (s *Server) also(list []liveCall) error {
	nodes := s.Engine.Nodes()
	for i := range list {
		c := &list[i]
		if n := nodes[c.NodeID]; n == nil || !n.Proxy() {
			continue
		}
		l, err := s.twins(&c.Call)
		if err != nil {
			return err
		}
		for _, t := range l {
			c.Also = append(c.Also, t.NodeID)
		}
	}
	return nil
}
