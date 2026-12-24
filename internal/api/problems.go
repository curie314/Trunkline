package api

import (
	"cmp"
	"database/sql"
	"net/http"
	"slices"
	"time"

	"trunkline/internal/store"
)

// A problem is worth a line on the overview when it hit this many call legs in
// the last hour, and this share of all legs of the same carrier or server.
const (
	problemLegs  = 5
	problemShare = 20 // %
	problemMax   = 3
)

type problem struct {
	Kind   string `json:"kind"` // peer: it refused or ignored calls, server: ours did, audio: poor sound with a peer
	NodeID int64  `json:"node_id"`
	IP     string `json:"ip"`
	Name   string `json:"name"`
	Dir    string `json:"dir"`
	Result string `json:"result"`
	Code   int    `json:"code"`
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
	Total  int64  `json:"total"` // all legs it is a share of
}

// problems says what stands out in the last hour. Outbound legs show which
// peer gave an error. The same error then comes back on the inbound leg, so
// the server itself is only named when the error did not come from a peer.
func (s *Server) problems(w http.ResponseWriter, r *http.Request, u *User) error {
	ids, err := s.scope(r, u, false)
	if err != nil {
		return err
	}
	type group struct {
		problem
		poor, heard int64
		failed      bool
	}
	from := time.Now().Add(-time.Hour).UnixMilli()
	groups, err := store.All(s.DB, func(rs *sql.Rows, g *group) error {
		return rs.Scan(&g.NodeID, &g.Dir, &g.IP, &g.failed, &g.Result, &g.Code, &g.Reason, &g.Count, &g.heard, &g.poor)
	}, `SELECT node_id, direction, peer_ip, bad, CASE WHEN bad THEN result ELSE '' END, CASE WHEN bad AND result<>'timeout' THEN code ELSE 0 END, MAX(reason),
		COUNT(*), SUM(reports>0), SUM(reports>0 AND mos<3.6) FROM (
			SELECT *, answer=0 AND state='ended' AND result IN ('failed','rejected','timeout') bad FROM calls WHERE `+store.In("node_id", ids)+` AND start>=?`+once(r)+`)
		GROUP BY 1,2,3,4,5,6`, from)
	if err != nil {
		return err
	}
	names, err := s.peerNames(ids)
	if err != nil {
		return err
	}
	type side struct {
		node    int64
		dir, ip string
	}
	type cause struct {
		node   int64
		dir    string
		result string
		code   int
	}
	total, heard, poor := map[side]int64{}, map[peerKey]int64{}, map[peerKey]int64{}
	sum := map[cause]int64{}
	reason := map[cause]string{}
	for _, g := range groups {
		total[side{g.NodeID, g.Dir, g.IP}] += g.Count
		total[side{g.NodeID, g.Dir, ""}] += g.Count
		heard[peerKey{g.NodeID, g.IP}] += g.heard
		poor[peerKey{g.NodeID, g.IP}] += g.poor
		if g.failed {
			c := cause{g.NodeID, g.Dir, g.Result, g.Code}
			sum[c] += g.Count
			reason[c] = g.Reason
		}
	}
	stands := func(n, of int64) bool { return n >= problemLegs && n*100 >= of*problemShare }
	var calls, audio []problem
	for _, g := range groups {
		if t := total[side{g.NodeID, "out", g.IP}]; g.failed && g.Dir == "out" && stands(g.Count, t) {
			p := g.problem
			p.Kind, p.Name, p.Total = "peer", names[peerKey{g.NodeID, g.IP}], t
			calls = append(calls, p)
		}
	}
	for c, n := range sum {
		if t := total[side{c.node, "in", ""}]; c.dir == "in" && stands(n, t) && n > 2*sum[cause{c.node, "out", c.result, c.code}] {
			calls = append(calls, problem{Kind: "server", NodeID: c.node, Dir: "in", Result: c.result, Code: c.code, Reason: reason[c], Count: n, Total: t})
		}
	}
	for k, n := range poor {
		if stands(n, heard[k]) {
			audio = append(audio, problem{Kind: "audio", NodeID: k.node, IP: k.ip, Name: names[k], Result: "poor", Count: n, Total: heard[k]})
		}
	}
	for _, l := range [][]problem{calls, audio} {
		slices.SortFunc(l, func(a, b problem) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.NodeID, b.NodeID), cmp.Compare(a.IP, b.IP), cmp.Compare(a.Code, b.Code))
		})
	}
	all := append(append([]problem{}, calls...), audio...)
	var legs int64
	for k, n := range total {
		if k.ip == "" {
			legs += n
		}
	}
	return reply(w, map[string]any{"problems": all[:min(len(all), problemMax)], "more": max(0, len(all)-problemMax), "legs": legs})
}
