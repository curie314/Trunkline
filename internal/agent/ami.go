package agent

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AMIConfig reaches Asterisk's manager interface, used read-only for queues.
type AMIConfig struct {
	Addr, User, Secret string
}

type Member struct {
	Name     string `json:"name"`
	State    string `json:"state"` // ready, talking, ringing, paused, offline
	Taken    int    `json:"taken"`
	LastCall int64  `json:"last_call"` // Unix seconds
}

type Queue struct {
	Name      string   `json:"name"`
	Waiting   int      `json:"waiting"`
	Longest   int      `json:"longest"` // seconds
	Completed int      `json:"completed"`
	Abandoned int      `json:"abandoned"`
	Hold      int      `json:"hold"` // average seconds
	Talk      int      `json:"talk"`
	SLTarget  int      `json:"sl_target"`
	SL        float64  `json:"sl"` // percent answered within the target
	Members   []Member `json:"members"`
}

func queues(c AMIConfig) ([]Queue, error) {
	conn, err := net.DialTimeout("tcp", c.Addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	br := bufio.NewReader(conn)
	if hello, err := br.ReadString('\n'); err != nil || !strings.HasPrefix(hello, "Asterisk Call Manager") {
		return nil, errors.New("this is not an Asterisk manager port")
	}
	r := textproto.NewReader(br)
	for _, v := range []string{c.User, c.Secret} {
		if strings.ContainsAny(v, "\r\n") {
			return nil, errors.New("the manager login contains a line break")
		}
	}
	fmt.Fprintf(conn, "Action: Login\r\nUsername: %s\r\nSecret: %s\r\nEvents: off\r\n\r\n", c.User, c.Secret)
	h, err := r.ReadMIMEHeader()
	if err != nil {
		return nil, err
	}
	if h.Get("Response") != "Success" {
		return nil, fmt.Errorf("manager login refused: %s", h.Get("Message"))
	}
	fmt.Fprint(conn, "Action: QueueStatus\r\nActionID: q\r\n\r\n")
	m := map[string]*Queue{}
	for {
		h, err := r.ReadMIMEHeader()
		if err != nil {
			return nil, err
		}
		if h.Get("Response") == "Error" {
			return nil, fmt.Errorf("QueueStatus refused: %s", h.Get("Message"))
		}
		n := func(k string) int { v, _ := strconv.Atoi(h.Get(k)); return v }
		q := m[h.Get("Queue")]
		switch h.Get("Event") {
		case "QueueParams":
			sl, _ := strconv.ParseFloat(h.Get("ServicelevelPerf"), 64)
			m[h.Get("Queue")] = &Queue{Name: h.Get("Queue"), Waiting: n("Calls"), Completed: n("Completed"), Abandoned: n("Abandoned"),
				Hold: n("Holdtime"), Talk: n("TalkTime"), SLTarget: n("ServiceLevel"), SL: sl, Members: []Member{}}
		case "QueueMember":
			if q != nil {
				q.Members = append(q.Members, Member{Name: h.Get("Name"), State: memberState(n("Status"), h.Get("Paused") == "1", h.Get("InCall") == "1"),
					Taken: n("CallsTaken"), LastCall: int64(n("LastCall"))})
			}
		case "QueueEntry":
			if q != nil {
				q.Longest = max(q.Longest, n("Wait"))
			}
		case "QueueStatusComplete":
			fmt.Fprint(conn, "Action: Logoff\r\n\r\n")
			out := []Queue{}
			for _, q := range m {
				out = append(out, *q)
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
	}
}

// memberState maps Asterisk device states (AST_DEVICE_*).
func memberState(s int, paused, inCall bool) string {
	switch {
	case s == 4 || s == 5: // invalid, unavailable
		return "offline"
	case inCall || s == 2 || s == 3 || s == 7 || s == 8: // in use, busy, ringing in use, on hold
		return "talking"
	case s == 6:
		return "ringing"
	case paused:
		return "paused"
	}
	return "ready"
}
