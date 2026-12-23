package loadtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

type Config struct {
	Endpoint string        // an existing PJSIP endpoint; empty picks one
	Max      int           // calls at once in the last step
	Step     time.Duration // how long each step lasts
	Watch    string        // a web page that has to stay fast
	MaxCPU   float64       // stop above this share of the whole machine, in percent
	MinFree  float64       // stop below this much available memory, in MB
	DB       string        // Trunkline's database, to compare; may be missing
	Spool    string        // Asterisk's spool folder
	Busy     bool          // run even while other calls are in progress
	Out      io.Writer
	Run      func(args ...string) (string, error) // runs asterisk -rx
}

// Console runs one Asterisk command.
func Console(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "asterisk", "-rx", strings.Join(args, " ")).CombinedOutput()
	return string(b), err
}

const (
	callTime = 35 * time.Second // on average
	lifetime = 90               // seconds after which Asterisk ends a call by itself
	hottest  = 80               // degrees; a Raspberry Pi slows itself down from here
	prefix   = "trunkline-loadtest-"
)

type step struct {
	target, calls   int
	cpu, free, temp float64
	core, mem       map[string]float64
	page, pageMax   time.Duration
	loss            float64
	throttled       time.Duration
}

type test struct {
	Config
	id      string // marks this run in call search
	phone   *phone
	placed  int
	start   time.Time
	page    *pageWatch
	history []usage // the last 10 seconds
}

func (t *test) say(f string, a ...any) { fmt.Fprintf(t.Out, f+"\n", a...) }

// Run does the whole test. Cancelling ctx hangs up every call at once.
func Run(ctx context.Context, c Config) error {
	t := &test{Config: c, id: "loadtest-" + time.Now().Format("150405")}
	if err := t.prepare(); err != nil {
		return err
	}
	var err error
	if t.phone, err = newPhone(func() time.Duration {
		return callTime - 5*time.Second + time.Duration(rand.IntN(10000))*time.Millisecond
	}); err != nil {
		return err
	}
	defer t.phone.close()
	stop := make(chan struct{})
	defer close(stop)
	go t.phone.run(stop)

	sizes := steps(c.Max)
	t.say("Asterisk will call a test phone inside this program, through endpoint %s.", t.Endpoint)
	t.say("Steps: %s calls at once, %s each. Press Ctrl+C to hang up everything and stop.", strings.Trim(fmt.Sprint(sizes), "[]"), c.Step)
	t.say("It stops by itself above %.0f%% CPU, below %.0f MB of free memory, or above %d degrees.", c.MaxCPU, c.MinFree, hottest)
	t.say("\nMeasuring the machine without test calls for 10 seconds ...")
	if c.Watch != "" {
		t.page = newPageWatch(c.Watch)
		defer t.page.stop()
	}
	idle, reason := t.measure(ctx, 0, 10*time.Second)
	if t.page != nil && reason == "" {
		if err := t.page.baseline(); err != nil {
			return err
		}
		t.say("%s answers in %s. The test stops if that rises above %s or the page fails.", c.Watch, ms(t.page.normal), ms(t.page.limit()))
	}
	t.start = time.Now()
	t.say("\n%s", header)
	t.say("%s", idle.row())
	all := []step{idle}
	for _, n := range sizes {
		if reason != "" || ctx.Err() != nil {
			break
		}
		var s step
		s, reason = t.measure(ctx, n, c.Step)
		all = append(all, s)
		t.say("%s", s.row())
	}
	switch {
	case ctx.Err() != nil:
		t.say("\nStopped by you. Hanging up.")
	case reason != "":
		t.say("\nSTOPPED EARLY: %s Hanging up.", reason)
	default:
		t.say("\nAll steps done. Hanging up.")
	}
	t.finish()
	t.report(all)
	return nil
}

// steps grows to the highest number, small steps first.
func steps(top int) (l []int) {
	for _, n := range []int{5, 10, 20, 35, 50, 75, 100, 150, 200, 300, 400, 500} {
		if n < top {
			l = append(l, n)
		}
	}
	return append(l, top)
}

func (t *test) prepare() error {
	if os.Geteuid() != 0 {
		return errors.New("run this with sudo: it hands calls to Asterisk through its spool folder")
	}
	if t.Max < 1 || t.Max > 500 {
		return errors.New("-max must be between 1 and 500")
	}
	out, err := t.Config.Run("core show channels count")
	m := regexp.MustCompile(`(\d+) active channel`).FindStringSubmatch(out)
	if err != nil || m == nil {
		return fmt.Errorf("Asterisk does not answer here: %s", strings.TrimSpace(out))
	}
	if m[1] != "0" && !t.Busy {
		return fmt.Errorf("%s channel(s) are in use by other calls. Wait until they end, or add -during-calls to test anyway", m[1])
	}
	if out, _ := t.Config.Run("module show like pbx_spool"); !strings.Contains(out, "Running") {
		return errors.New("Asterisk has not loaded pbx_spool.so, which this test needs. Load it with: sudo asterisk -rx 'module load pbx_spool.so'")
	}
	out, _ = t.Config.Run("pjsip show endpoints")
	var names []string
	for _, x := range regexp.MustCompile(`(?m)^ *Endpoint:\s+([^\s/<]+)`).FindAllStringSubmatch(out, -1) {
		names = append(names, x[1])
	}
	if t.Endpoint == "" && len(names) > 0 {
		t.Endpoint = names[0]
	}
	if !slices.Contains(names, t.Endpoint) {
		return fmt.Errorf("Asterisk has no PJSIP endpoint %q. It has: %s", t.Endpoint, strings.Join(names, ", "))
	}
	if _, err := os.Stat(filepath.Join(t.Spool, "outgoing")); err != nil {
		return fmt.Errorf("the spool folder of Asterisk was not found, give it with -spool: %w", err)
	}
	t.clean()
	return nil
}

// place hands one call to Asterisk. The file appears in the folder complete.
func (t *test) place() error {
	t.placed++
	name := fmt.Sprintf("%s%s-%04d", prefix, t.id, t.placed)
	body := fmt.Sprintf(`Channel: PJSIP/%s/sip:%s-%04d@%s
CallerID: "Load test" <loadtest>
MaxRetries: 0
WaitTime: 15
Setvar: TIMEOUT(absolute)=%d
Application: Echo
`, t.Endpoint, t.id, t.placed, t.phone.addr(), lifetime)
	dir := filepath.Join(t.Spool, "outgoing")
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	tmp := filepath.Join(t.Spool, name)
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	if o, ok := st.Sys().(*syscall.Stat_t); ok {
		err = os.Chown(tmp, int(o.Uid), int(o.Gid))
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// clean removes call files that Asterisk has not taken yet.
func (t *test) clean() {
	for _, d := range []string{t.Spool, filepath.Join(t.Spool, "outgoing")} {
		l, _ := filepath.Glob(filepath.Join(d, prefix+"*"))
		for _, f := range l {
			os.Remove(f)
		}
	}
}

// measure keeps target calls up for a while and returns the figures, and a
// reason if the test has to stop.
func (t *test) measure(ctx context.Context, target int, d time.Duration) (s step, reason string) {
	first := readUsage()
	c0, _ := t.phone.snapshot()
	t.history = nil
	s = step{target: target, free: first.free, mem: map[string]float64{}, core: map[string]float64{}}
	if t.page != nil {
		t.page.take()
	}
	end, tick := time.Now().Add(d), time.NewTicker(500*time.Millisecond)
	defer tick.Stop()
	last := first
	for n := 0; time.Now().Before(end) && reason == ""; n++ {
		select {
		case <-ctx.Done():
			reason = "Stopped."
			continue
		case <-tick.C:
		}
		c, up := t.phone.snapshot()
		s.calls = max(s.calls, up)
		waiting := t.placed - c.arrived // handed over, not here yet
		// One or a few every half second, enough to keep the largest step filled.
		for n := min(1+target/40, target-up-max(0, waiting)); n > 0 && reason == ""; n-- {
			if err := t.place(); err != nil {
				reason = "Handing a call to Asterisk failed: " + err.Error() + "."
			}
		}
		if n%4 == 3 {
			last = readUsage()
			t.history = append(t.history, last)
			if len(t.history) > 6 {
				t.history = t.history[1:]
			}
			s.free, s.temp = min(s.free, last.free), max(s.temp, last.celsius)
			for k, v := range last.mem {
				s.mem[k] = max(s.mem[k], v)
			}
			if r := t.trouble(last, c, target); r != "" {
				reason = r
			}
		}
	}
	last = readUsage()
	s.cpu, s.throttled = last.cpuSince(first), last.throttled-first.throttled
	for _, k := range []string{"asterisk", "server", "agent"} {
		s.core[k] = last.coreSince(first, k)
	}
	if t.page != nil {
		s.page, s.pageMax = t.page.take()
	}
	if c, _ := t.phone.snapshot(); c.sent > c0.sent {
		s.loss = max(0, 100*(1-float64(c.echoed-c0.echoed)/float64(c.sent-c0.sent)))
	}
	return s, reason
}

// trouble says why the test should stop now, or nothing.
func (t *test) trouble(u usage, c counts, target int) string {
	h := t.history
	if u.free < t.MinFree {
		return fmt.Sprintf("Only %.0f MB of memory is free.", u.free)
	}
	if u.celsius >= hottest {
		return fmt.Sprintf("The processor is at %.0f degrees.", u.celsius)
	}
	if len(h) == 6 { // 10 seconds apart
		if v := u.cpuSince(h[0]); v > t.MaxCPU {
			return fmt.Sprintf("The machine was %.0f%% busy for 10 seconds.", v)
		}
	}
	if t.page != nil {
		if r := t.page.trouble(); r != "" {
			return r
		}
	}
	t.phone.mu.Lock()
	codec := t.phone.codecErr
	t.phone.mu.Unlock()
	if codec {
		return fmt.Sprintf("Endpoint %s offers no G.711 without encryption. Choose another one with -endpoint.", t.Endpoint)
	}
	if target > 0 && t.placed-c.arrived > 4+t.placed/10 {
		return "Asterisk accepted calls but did not place them. Look at: sudo asterisk -rvvv"
	}
	return ""
}

// finish hangs up and waits until Asterisk has confirmed it.
func (t *test) finish() {
	t.clean()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		t.phone.hangUp()
		if _, up := t.phone.snapshot(); up == 0 {
			break
		}
	}
	time.Sleep(time.Second) // late calls are refused meanwhile
}

const header = "calls     machine            CPU in % of one core         memory in MB           lowest free   temp    page          audio\n" +
	"at once   CPU of all    Asterisk  server  agent   Asterisk  server  agent     memory               median / worst  lost"

func (s step) row() string {
	temp, page, loss := "-", "-", "-"
	if s.temp > 0 {
		temp = fmt.Sprintf("%.0f°", s.temp)
	}
	if s.page > 0 {
		page = ms(s.page) + " / " + ms(s.pageMax)
	}
	if s.target > 0 {
		loss = fmt.Sprintf("%.1f%%", s.loss)
	}
	return fmt.Sprintf("%-9s %6.0f%%     %8.0f%% %6.1f%% %5.1f%%   %8.0f %7.0f %6.0f   %7.0f MB   %-6s  %-15s %s", map[bool]string{true: "none", false: strconv.Itoa(s.calls)}[s.target == 0],
		s.cpu, s.core["asterisk"], s.core["server"], s.core["agent"], s.mem["asterisk"], s.mem["server"], s.mem["agent"], s.free, temp, page, loss)
}

func ms(d time.Duration) string { return fmt.Sprintf("%d ms", d.Milliseconds()) }

type recorded struct {
	calls, answered, ended int
	mos                    sql.NullFloat64
}

func (t *test) recorded() (r recorded, err error) {
	db, err := sql.Open("sqlite", "file:"+t.DB+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return r, err
	}
	defer db.Close()
	err = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(answer>0),0), COALESCE(SUM(end>0 AND answer>0),0), AVG(NULLIF(mos,0)) FROM calls WHERE start>=? AND to_user LIKE ?`,
		t.start.Add(-time.Minute).UnixMilli(), t.id+"-%").Scan(&r.calls, &r.answered, &r.ended, &r.mos)
	return r, err
}

func (t *test) report(all []step) {
	c, left := t.phone.snapshot()
	t.say("\nResult")
	t.say("                     test phone   Trunkline")
	var r recorded
	err := errors.New("no database here")
	if _, e := os.Stat(t.DB); e == nil {
		for range 20 { // the agent and the server pass calls on in batches
			if r, err = t.recorded(); err != nil || r.calls >= c.arrived && r.ended >= c.completed {
				break
			}
			time.Sleep(time.Second)
		}
	}
	row := func(name string, a, b int) {
		if err != nil {
			t.say("  %-18s %8d            ?", name, a)
		} else {
			t.say("  %-18s %8d     %8d", name, a, b)
		}
	}
	row("calls", c.arrived, r.calls)
	row("answered", c.answered, r.answered)
	row("then hung up", c.completed, r.ended)
	switch {
	case err != nil:
		t.say("\nTrunkline's database could not be read (%v). Compare the numbers in Call search instead.", err)
	case c.arrived == 0:
		t.say("\nNo call was made, so there is nothing to compare.")
	case r.calls == c.arrived && r.answered == c.answered && r.ended == c.completed:
		t.say("\nTrunkline recorded every call.")
	default:
		t.say("\nThe numbers DIFFER. Run: sudo trunkline check")
	}
	if r.mos.Valid {
		t.say("Average voice quality in Trunkline: MOS %.2f", r.mos.Float64)
	}
	var held time.Duration
	for _, s := range all {
		held += s.throttled
	}
	if held > 100*time.Millisecond {
		t.say("The Trunkline server was held back by its own CPU limit for %.1f seconds in total.", held.Seconds())
	}
	if t.placed > c.arrived {
		t.say("%d more call(s) were being set up when the test ended.", t.placed-c.arrived)
	}
	if left > 0 {
		t.say("%d call(s) did not confirm the hang-up. Asterisk ends them by itself within %d seconds.", left, lifetime)
	}
	t.say("See the calls in Trunkline: Call search, Number: %s", t.id)
}

// pageWatch opens a web page again and again and notes how long it takes.
type pageWatch struct {
	url    string
	normal time.Duration
	quit   context.CancelFunc

	mu    sync.Mutex
	took  []time.Duration
	slow  int
	fails int
	err   error
}

func newPageWatch(url string) *pageWatch {
	ctx, quit := context.WithCancel(context.Background())
	w := &pageWatch{url: url, quit: quit}
	go func() {
		client := &http.Client{Timeout: 10 * time.Second}
		for ctx.Err() == nil {
			d, err := fetch(ctx, client, url)
			w.mu.Lock()
			if err != nil {
				w.fails, w.err = w.fails+1, err
			} else {
				w.took, w.fails = append(w.took, d), 0
				if w.normal > 0 && d > w.limit() {
					w.slow++
				} else {
					w.slow = 0
				}
			}
			w.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
	return w
}

func fetch(ctx context.Context, client *http.Client, url string) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Trunkline load test")
	t := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return 0, err
	}
	if res.StatusCode >= 400 {
		return 0, fmt.Errorf("it answered %s", res.Status)
	}
	return time.Since(t), nil
}

func (w *pageWatch) stop() { w.quit() }

// limit is far enough above normal that chance does not end the test.
func (w *pageWatch) limit() time.Duration {
	return max(3*w.normal, w.normal+300*time.Millisecond)
}

// baseline takes the first measurements as normal.
func (w *pageWatch) baseline() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil || w.normal == 0 {
		return fmt.Errorf("%s does not work before the test has started, so nothing was started: %v", w.url, w.err)
	}
	return nil
}

// take returns the median and the worst answer since the last take.
func (w *pageWatch) take() (median, worst time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.took) == 0 {
		return 0, 0
	}
	slices.Sort(w.took)
	median, worst = w.took[len(w.took)/2], w.took[len(w.took)-1]
	w.took = nil
	if w.normal == 0 {
		w.normal = median
	}
	return median, worst
}

func (w *pageWatch) trouble() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.fails >= 2:
		return fmt.Sprintf("%s failed twice in a row: %v.", w.url, w.err)
	case w.slow >= 3:
		return fmt.Sprintf("%s was slower than %s three times in a row.", w.url, ms(w.limit()))
	}
	return ""
}
