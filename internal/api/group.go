package api

import (
	"cmp"
	"slices"
	"strings"

	"trunkline/internal/engine"
	"trunkline/internal/store"
)

// How far apart two legs of one call may start when nothing but the numbers
// and the time tells that they belong together. The second leg follows the first.
const (
	legBefore = int64(500)
	legAfter  = int64(60000)
)

// grouper puts the legs of a list together into calls. Every leg leads to one
// first leg, and legs with the same first leg are one call. That way no leg can
// be in two calls, whichever leg the search starts from.
type grouper struct {
	s       *Server
	proxies map[int64]bool
	near    map[[2]int64][]engine.Call // legs of a server that start in one minute
	recs    map[int64][]engine.Call
	roots   map[int64]root
}

type root struct {
	leg     engine.Call // the first leg, as its lowest-numbered record
	certain bool        // the servers say so, rather than the numbers and the time
}

func (s *Server) grouper() *grouper {
	g := &grouper{s: s, proxies: map[int64]bool{}, near: map[[2]int64][]engine.Call{}, recs: map[int64][]engine.Call{}, roots: map[int64]root{}}
	for id, n := range s.Engine.Nodes() {
		g.proxies[id] = n.Proxy()
	}
	return g
}

func (g *grouper) find(where string, args ...any) ([]engine.Call, error) {
	return store.All(g.s.DB, engine.ScanCall, `SELECT `+engine.CallCols+` FROM calls WHERE `+where, args...)
}

// between returns the legs of a server that start in a span of time.
func (g *grouper) between(node, from, to int64) ([]*engine.Call, error) {
	var out []*engine.Call
	for m := from / 60000; m <= to/60000; m++ {
		k := [2]int64{node, m}
		l, ok := g.near[k]
		if !ok {
			var err error
			if l, err = g.find(`node_id=? AND start>=? AND start<? ORDER BY start`, node, m*60000, (m+1)*60000); err != nil {
				return nil, err
			}
			g.near[k] = l
		}
		// A busy server has thousands of legs in a minute, so skip to the first.
		i, _ := slices.BinarySearchFunc(l, from, func(c engine.Call, t int64) int { return cmp.Compare(c.Start, t) })
		for ; i < len(l) && l[i].Start <= to; i++ {
			out = append(out, &l[i])
		}
	}
	return out, nil
}

// alike tells whether two legs have a number in common. A PBX often adds or
// removes a prefix, so the end of a long number is enough.
func alike(a, b *engine.Call) bool {
	if a.ToUser != "" && a.ToUser == b.ToUser || a.FromUser != "" && a.FromUser != "anonymous" && a.FromUser == b.FromUser {
		return true
	}
	return len(a.ToUser) >= 7 && len(b.ToUser) >= 7 && (strings.HasSuffix(a.ToUser, b.ToUser) || strings.HasSuffix(b.ToUser, a.ToUser))
}

// guessFirst finds the leg that most likely led to an outbound one: it has a
// number in common, was still open, and is the closest in time.
func (g *grouper) guessFirst(out *engine.Call) (*engine.Call, error) {
	if out.Direction != "out" || out.FromUser == "" && out.ToUser == "" {
		return nil, nil
	}
	l, err := g.between(out.NodeID, out.Start-legAfter, out.Start+legBefore)
	if err != nil {
		return nil, err
	}
	var best *engine.Call
	rank := func(c *engine.Call) (int, int64, int64) {
		both := 1
		if c.ToUser == out.ToUser && c.FromUser == out.FromUser {
			both = 0
		}
		return both, max(c.Start-out.Start, out.Start-c.Start), c.ID
	}
	for _, c := range l {
		if c.Direction != "in" || c.CallID == out.CallID || !alike(c, out) || c.End != 0 && c.End < out.Start || out.End != 0 && c.Start > out.End {
			continue
		}
		if best != nil {
			a1, a2, a3 := rank(c)
			b1, b2, b3 := rank(best)
			if cmp.Or(cmp.Compare(a1, b1), cmp.Compare(a2, b2), cmp.Compare(a3, b3)) > 0 {
				continue
			}
		}
		best = c
	}
	return best, nil
}

// guessNext finds the outbound legs whose most likely first leg is this one.
func (g *grouper) guessNext(in *engine.Call) ([]engine.Call, error) {
	if in.Direction != "in" {
		return nil, nil
	}
	l, err := g.between(in.NodeID, in.Start-legBefore, in.Start+legAfter)
	if err != nil {
		return nil, err
	}
	var next []engine.Call
	for _, c := range l {
		if c.Direction != "out" || !alike(in, c) {
			continue
		}
		first, err := g.guessFirst(c)
		if err != nil {
			return nil, err
		}
		if first != nil && first.ID == in.ID {
			next = append(next, *c)
		}
	}
	return next, nil
}

// records returns a leg as every server of the company recorded it, in a fixed order.
func (g *grouper) records(c *engine.Call) ([]engine.Call, error) {
	if l, ok := g.recs[c.ID]; ok {
		return l, nil
	}
	l := []engine.Call{*c}
	if len(g.s.Engine.Together(c.NodeID)) > 1 {
		tw, err := g.s.twins(c)
		if err != nil {
			return nil, err
		}
		l = append(l, tw...)
		slices.SortFunc(l, func(a, b engine.Call) int { return cmp.Or(cmp.Compare(a.NodeID, b.NodeID), cmp.Compare(a.ID, b.ID)) })
	}
	g.recs[c.ID] = l
	return l, nil
}

// ends returns the records of servers that end a leg and start another. A
// proxy only passes legs on, so it says nothing about that unless it is alone.
func (g *grouper) ends(c *engine.Call) ([]engine.Call, error) {
	l, err := g.records(c)
	if err != nil {
		return nil, err
	}
	pbx := slices.DeleteFunc(slices.Clone(l), func(x engine.Call) bool { return g.proxies[x.NodeID] })
	if len(pbx) == 0 {
		return l, nil
	}
	return pbx, nil
}

// before returns the leg that led to this one on the same server, if any.
func (g *grouper) before(c *engine.Call) (*engine.Call, bool, error) {
	if c.RelatedID != "" && c.RelatedID != c.CallID {
		l, err := g.find(`node_id=? AND call_id=?`, c.NodeID, c.RelatedID)
		if err == nil && len(l) == 0 { // the first leg was not recorded, so the earliest of the others stands for it
			l, err = g.find(`node_id=? AND related_id=? ORDER BY start, id LIMIT 1`, c.NodeID, c.RelatedID)
		}
		if err != nil {
			return nil, false, err
		}
		if len(l) > 0 && l[0].ID != c.ID {
			return &l[0], true, nil
		}
	}
	p, err := g.guessFirst(c)
	return p, false, err
}

// root follows a leg back to the first one of its call.
func (g *grouper) root(c *engine.Call) (root, error) {
	if r, ok := g.roots[c.ID]; ok {
		return r, nil
	}
	at, r := *c, root{certain: true}
	seen := []string{c.CallID}
walk:
	for len(seen) < maxLegs {
		l, err := g.ends(&at)
		if err != nil {
			return r, err
		}
		for i := range l {
			p, certain, err := g.before(&l[i])
			if err != nil {
				return r, err
			}
			if p != nil && !slices.Contains(seen, p.CallID) {
				at, seen = *p, append(seen, p.CallID)
				r.certain = r.certain && certain
				continue walk
			}
		}
		break
	}
	l, err := g.records(&at)
	if err != nil {
		return r, err
	}
	r.leg = l[0]
	g.roots[c.ID] = r
	return r, nil
}

// legs returns all legs of the call that starts with first, and whether the
// servers themselves say that they belong together.
func (g *grouper) legs(first *engine.Call) (legs [][]engine.Call, certain bool, err error) {
	certain = true
	todo, seen := []engine.Call{*first}, map[string]bool{first.CallID: true}
	for len(todo) > 0 {
		recs, err := g.records(&todo[0])
		if err != nil {
			return nil, false, err
		}
		legs = append(legs, recs)
		ends, err := g.ends(&todo[0])
		if err != nil {
			return nil, false, err
		}
		todo = todo[1:]
		for i := range ends {
			c := &ends[i]
			next, err := g.find(`node_id=? AND related_id IN (?,NULLIF(?,''))`, c.NodeID, c.CallID, c.RelatedID)
			if err != nil {
				return nil, false, err
			}
			guess, err := g.guessNext(c)
			if err != nil {
				return nil, false, err
			}
			for _, n := range append(next, guess...) {
				if seen[n.CallID] {
					continue
				}
				r, err := g.root(&n)
				if err != nil {
					return nil, false, err
				}
				if r.leg.ID != first.ID {
					continue
				}
				seen[n.CallID] = true
				certain = certain && r.certain
				todo = append(todo, n)
			}
		}
	}
	return legs, certain, nil
}

// callRow is one call in the list: its first leg, and all legs when there are more.
type callRow struct {
	liveCall
	Legs    []legRow `json:"legs,omitempty"`
	Certain bool     `json:"certain"` // the servers say which legs belong together
}

type legRow struct {
	liveCall
	Match bool `json:"match"` // the leg itself is what was searched for
}

// rows turns legs that match a search, newest first, into one row per call. A
// call stands where its earliest matching leg is, so it is never on two pages.
// where and args are the search, node the one selected server or 0.
func (s *Server) rows(g *grouper, list []engine.Call, node int64, where string, args []any) ([]callRow, error) {
	type group struct {
		at      *engine.Call
		legs    [][]engine.Call
		certain bool
	}
	var groups []group
	var ids []int64
	for i := range list {
		c := &list[i]
		r, err := g.root(c)
		if err != nil {
			return nil, err
		}
		legs, certain, err := g.legs(&r.leg)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(legs, func(l []engine.Call) bool {
			return slices.ContainsFunc(l, func(x engine.Call) bool { return x.ID == c.ID })
		}) {
			legs, certain = [][]engine.Call{{*c}}, true // never lose a leg that was found
		}
		groups = append(groups, group{c, legs, certain})
		for _, l := range legs {
			for _, x := range l {
				ids = append(ids, x.ID)
			}
		}
	}
	type mark struct{ match, dup bool }
	marks := map[int64]mark{}
	if len(ids) > 0 {
		rows, err := s.DB.Query(`SELECT id, (`+where+`), dup FROM calls WHERE `+store.In("id", ids), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var m mark
			if err := rows.Scan(&id, &m.match, &m.dup); err != nil {
				return nil, err
			}
			marks[id] = m
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	type row struct {
		legs    int
		certain bool
	}
	var shown []row
	var flat []engine.Call
	for _, gr := range groups {
		earlier := false
		var legs []engine.Call
		for _, l := range gr.legs {
			// The records that the figures count: those of the selected server, or one per leg.
			l = slices.DeleteFunc(slices.Clone(l), func(x engine.Call) bool {
				return x.ID != gr.at.ID && (node != 0 && x.NodeID != node || node == 0 && marks[x.ID].dup)
			})
			for _, x := range l {
				if marks[x.ID].match && (x.Start < gr.at.Start || x.Start == gr.at.Start && x.ID < gr.at.ID) {
					earlier = true
				}
			}
			legs = append(legs, l...)
		}
		if earlier {
			continue
		}
		slices.SortStableFunc(legs[1:], func(a, b engine.Call) int { return cmp.Compare(a.Start, b.Start) })
		shown = append(shown, row{len(legs), gr.certain})
		flat = append(flat, legs...)
	}
	named, err := s.named(flat)
	if err != nil {
		return nil, err
	}
	if node == 0 {
		if err := s.also(named); err != nil {
			return nil, err
		}
	}
	out := []callRow{}
	for _, gr := range shown {
		r := callRow{liveCall: named[0], Certain: gr.certain}
		if gr.legs > 1 {
			for _, l := range named[:gr.legs] {
				r.Legs = append(r.Legs, legRow{l, marks[l.ID].match})
			}
		}
		named = named[gr.legs:]
		out = append(out, r)
	}
	return out, nil
}
