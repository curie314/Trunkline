package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"trunkline/internal/tlspin"
)

// Check looks for the setup mistakes that leave Trunkline without data, and
// says how to fix each one. It changes nothing.
type Check struct {
	Out   io.Writer
	Units string // folder with the systemd units
	Conf  string // Trunkline's own settings
	PBX   string // file that tells that FreePBX runs here
	Run   func(name string, args ...string) (string, error)
	bad   int
}

func NewCheck(out io.Writer) *Check {
	return &Check{Out: out, Units: "/etc/systemd/system", Conf: "/etc/trunkline", PBX: "/etc/freepbx.conf", Run: func(name string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		return string(b), err
	}}
}

func (c *Check) ok(f string, a ...any)   { fmt.Fprintf(c.Out, "  ok    "+f+"\n", a...) }
func (c *Check) note(f string, a ...any) { fmt.Fprintf(c.Out, "  note  "+f+"\n", a...) }
func (c *Check) fix(what string, how ...string) {
	c.bad++
	fmt.Fprintf(c.Out, "  FIX   %s\n", what)
	for _, h := range how {
		fmt.Fprintf(c.Out, "          %s\n", h)
	}
}

// All runs every check that applies here and returns how many need a fix.
func (c *Check) All() int {
	srv, agent := c.unit("trunkline"), c.unit("trunkline-agent")
	if srv == nil && agent == nil {
		fmt.Fprintln(c.Out, "Neither the Trunkline server nor its agent is installed here.")
		return 1
	}
	if srv != nil {
		fmt.Fprintln(c.Out, "Monitoring server")
		c.server(srv)
	}
	if agent != nil {
		fmt.Fprintln(c.Out, "Agent")
		c.agent(agent)
	}
	if c.bad == 0 {
		fmt.Fprintln(c.Out, "Everything checked is fine.")
	} else {
		fmt.Fprintf(c.Out, "%d to fix.\n", c.bad)
	}
	return c.bad
}

// unit returns the program arguments in a systemd unit, or nil.
func (c *Check) unit(name string) []string {
	b, err := os.ReadFile(filepath.Join(c.Units, name+".service"))
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "ExecStart="); ok {
			return strings.Fields(v)
		}
	}
	return nil
}

// arg returns the last value of an option, which is the one that counts.
func arg(args []string, name string) string {
	v := ""
	for i, a := range args {
		if x, ok := strings.CutPrefix(a, name+"="); ok {
			v = x
		} else if a == name && i+1 < len(args) {
			v = args[i+1]
		}
	}
	return v
}

func (c *Check) env(file string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(filepath.Join(c.Conf, file))
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok && !strings.HasPrefix(k, "#") {
			m[k] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return m
}

// again is the command that repairs hep.conf and the manager login on FreePBX,
// where editing them by hand is easy to get wrong.
const again = "sudo ./install.sh agent --freepbx yes"

func (c *Check) freepbx() bool {
	_, err := os.Stat(c.PBX)
	return c.PBX != "" && err == nil
}

func (c *Check) active(unit string) bool {
	if out, _ := c.Run("systemctl", "is-active", unit); strings.TrimSpace(out) != "active" {
		c.fix("The service "+unit+" is not running.", "See why: sudo journalctl -u "+unit+" -n 30", "Start it: sudo systemctl restart "+unit)
		return false
	}
	c.ok("The service %s is running.", unit)
	return true
}

func (c *Check) server(args []string) {
	c.active("trunkline")
	args = append(args, strings.Fields(c.env("server.env")["TRUNKLINE_OPTIONS"])...)
	addr := arg(args, "-http")
	host, port, _ := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); host == "localhost" || ip != nil && ip.IsLoopback() {
		c.ok("It accepts connections from this machine only (%s).", addr)
	} else {
		c.note("Other machines can reach it on port %s. Let only your Asterisk servers and its users through your firewall.", port)
		c.note("To close it: sudo ./install.sh server --listen 127.0.0.1")
	}
	dir := filepath.Dir(arg(args, "-db"))
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) == nil && fs.Blocks > 0 {
		free := float64(fs.Bavail) * float64(fs.Bsize) / 1e9
		if used := 100 - 100*float64(fs.Bavail)/float64(fs.Blocks); free < 1 || used > 95 {
			c.fix(fmt.Sprintf("Only %.1f GB is free on the disk with the call data.", free), "Keep traces for fewer days: -keep-traces in "+c.Conf+"/server.env")
		} else {
			c.ok("%.1f GB is free on the disk with the call data.", free)
		}
	}
}

var (
	kamFile = regexp.MustCompile(`(?:^|\s)-f\s*(\S+)`)
	kamInc  = regexp.MustCompile(`(?m)^\s*(?:#!|!!)?(?:include|import)_file\s+"([^"]+)"`)
	kamURI  = regexp.MustCompile(`(?m)^\s*modparam\(\s*"siptrace"\s*,\s*"duplicate_uri"\s*,\s*"sips?:([^";]+)`)
	kamMode = regexp.MustCompile(`(?m)^\s*modparam\(\s*"siptrace"\s*,\s*"trace_mode"\s*,\s*(\d+)`)
	kamHEP  = regexp.MustCompile(`(?m)^\s*modparam\(\s*"siptrace"\s*,\s*"hep_mode_on"\s*,\s*1`)
	kamV3   = regexp.MustCompile(`(?m)^\s*modparam\(\s*"siptrace"\s*,\s*"hep_version"\s*,\s*3`)
)

// kamailio checks a Kamailio on this machine, and tells whether there is one.
func (c *Check) kamailio(args []string) bool {
	ps, _ := c.Run("ps", "-C", "kamailio", "-o", "args=")
	if !strings.Contains(ps, "kamailio") {
		return false
	}
	c.ok("Kamailio is running.")
	if sniff := arg(args, "-sniff"); sniff != "" {
		c.ok("SIP is read from the network on port %s, so kamailio.cfg needs no change.", sniff)
		return true
	}
	file := "/etc/kamailio/kamailio.cfg"
	if m := kamFile.FindStringSubmatch(ps); m != nil {
		file = m[1]
	}
	listen := arg(args, "-hep-listen")
	if listen == "" {
		listen = "127.0.0.1:9060"
	}
	const steps = "Compare it with the lines under Servers, Connection steps, then restart Kamailio."
	const other = "Or leave Kamailio as it is and read SIP from the network: sudo ./install.sh agent --sniff 5060"
	cfg, err := readKamailio(file, 0)
	uri, mode := kamURI.FindStringSubmatch(cfg), kamMode.FindStringSubmatch(cfg)
	switch {
	case err != nil:
		c.note("%s could not be read, so it is unknown whether Kamailio sends to the agent.", file)
	case uri == nil:
		c.fix(file+" does not send SIP to the agent.", steps, other)
	case uri[1] != listen:
		c.fix(file+" sends SIP to "+uri[1]+", not to the agent on "+listen+".", "Kamailio can send all its SIP to one place only. If that is a tool you need, keep it.", other)
	case !kamHEP.MatchString(cfg) || !kamV3.MatchString(cfg):
		c.fix(file+" does not send in the HEP version 3 format.", steps)
	case mode == nil && !strings.Contains(cfg, "sip_trace("):
		c.fix(file+" sets no trace_mode, so nothing is sent.", steps)
	default:
		c.ok("%s sends to the agent.", file)
	}
	// This asks the running Kamailio, which may be older than the file.
	switch out, err := c.Run("kamcmd", "siptrace.status", "check"); {
	case strings.Contains(out, "Enabled"):
		c.ok("Tracing is on in the running Kamailio.")
	case strings.Contains(out, "Disabled"):
		c.fix("Tracing is off in the running Kamailio.", "sudo kamcmd siptrace.status on", "And set  trace_on  to 1 in "+file+", or it is off again after a restart.")
	case strings.Contains(out, "not found") && uri != nil:
		c.fix("The running Kamailio does not have the siptrace module yet.", "Check the file: sudo kamailio -c", "Then, at a quiet time: sudo systemctl restart kamailio",
			"If it was restarted already, the lines are probably between #!ifdef and #!endif. Move them below  loadmodule \"sl.so\"")
	case err != nil && uri != nil:
		c.note("kamcmd cannot ask the running Kamailio, so it is unknown whether it was restarted since the file changed.")
	}
	return true
}

// readKamailio reads a configuration with the files it includes.
func readKamailio(file string, depth int) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil || depth > 5 {
		return "", err
	}
	s := string(b)
	for _, m := range kamInc.FindAllStringSubmatch(s, -1) {
		p := m[1]
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(file), p)
		}
		t, _ := readKamailio(p, depth+1)
		s += "\n" + t
	}
	return s, nil
}

var modules = []string{"res_hep", "res_hep_pjsip", "res_hep_rtcp"}

func (c *Check) agent(args []string) {
	c.active("trunkline-agent")
	env := c.env("agent.env")
	if err := c.reach(arg(args, "-server"), env["TRUNKLINE_KEY"], arg(args, "-pin")); err != nil {
		how := "Check the address, and that a firewall lets this machine through."
		if se, ok := err.(statusError); ok && se.code == 401 {
			how = "The key was replaced or its server removed. Make a new key under Servers, Connection steps."
		}
		c.fix(fmt.Sprintf("The monitoring server %s does not accept this agent: %v", arg(args, "-server"), err), how)
	} else {
		c.ok("The monitoring server accepts this agent.")
	}

	kam := c.kamailio(args)
	ver, err := c.Run("asterisk", "-rx", "core show version")
	if kam && (err != nil || !strings.Contains(ver, "Asterisk")) {
		return // a proxy on a machine of its own
	}
	if err != nil || !strings.Contains(ver, "Asterisk") {
		c.fix("Asterisk does not answer on its command line.", "Run this check with sudo. See if it runs: sudo asterisk -rx 'core show version'")
		return
	}
	c.ok("%s", strings.Join(strings.Fields(ver)[:min(2, len(strings.Fields(ver)))], " ")+" is running.")
	if sniff := arg(args, "-sniff"); sniff != "" {
		c.ok("SIP is read from the network on port %s, so Asterisk's HEP modules are not needed.", sniff)
	} else {
		c.hep(args)
	}
	c.manager()
	switch addr := arg(args, "-ami"); {
	case addr == "" && c.freepbx():
		c.note("Queue figures are off. To turn them on: %s", again)
	case addr == "":
		c.note("Queue figures are off. To turn them on, follow step 4 under Servers, Connection steps.")
	default:
		q, err := queues(AMIConfig{Addr: addr, User: env["AMI_USER"], Secret: env["AMI_SECRET"]})
		if err != nil && c.freepbx() {
			c.fix("Queues cannot be read: "+err.Error()+".", "Write the login again: "+again)
		} else if err != nil {
			c.fix("Queues cannot be read: "+err.Error()+".", "Compare the [trunkline] login in manager.conf with step 4 under Servers, Connection steps.",
				"After a change: sudo asterisk -rx 'manager reload'")
		} else {
			c.ok("Queue figures can be read: %d queue(s).", len(q))
		}
	}
}

var amiBind = regexp.MustCompile(`(?m)^\s*TCP Bindaddress:\s*(\S+)`)

// manager warns when Asterisk's manager port, which can control calls, is
// open to other machines. That is Asterisk's default once it is turned on.
func (c *Check) manager() {
	out, _ := c.Run("asterisk", "-rx", "manager show settings")
	m := amiBind.FindStringSubmatch(out)
	if m == nil {
		return
	}
	host, port, err := net.SplitHostPort(m[1])
	if ip := net.ParseIP(host); err == nil && ip != nil && !ip.IsLoopback() && c.freepbx() {
		c.note("Asterisk's manager port %s accepts connections from other machines (%s), as FreePBX sets it up.", port, host)
		c.note("Keep the port closed in your firewall.")
	} else if err == nil && ip != nil && !ip.IsLoopback() {
		c.note("Asterisk's manager port %s accepts connections from other machines (%s). If only this machine uses it,", port, host)
		c.note("set  bindaddr = 127.0.0.1  in manager.conf, then: sudo asterisk -rx 'manager reload'")
	}
}

func (c *Check) reach(server, key, pin string) error {
	var z bytes.Buffer
	gzip.NewWriter(&z).Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return postTo(ctx, &http.Client{Transport: tlspin.Transport(pin)}, strings.TrimRight(server, "/")+"/api/ingest/hep", key, "application/x-hep", "gzip", z.Bytes())
}

var confDir = regexp.MustCompile(`(?m)^\s*Configuration directory:\s*(\S+)`)

func (c *Check) hep(args []string) {
	dir := "/etc/asterisk"
	if out, err := c.Run("asterisk", "-rx", "core show settings"); err == nil {
		if m := confDir.FindStringSubmatch(out); m != nil {
			dir = m[1]
		}
	}
	shown, _ := c.Run("asterisk", "-rx", "module show like res_hep")
	var missing []string
	for _, m := range modules {
		running := false
		for _, l := range strings.Split(shown, "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == m+".so" && strings.Contains(l, "Running") && !strings.Contains(l, "Not Running") {
				running = true
			}
		}
		if !running {
			missing = append(missing, m)
		}
	}

	// hep.conf first: the modules refuse to load without it.
	listen := arg(args, "-hep-listen")
	if listen == "" {
		listen = "127.0.0.1:9060"
	}
	hepOK := false
	byHand := func(steps ...string) []string {
		if c.freepbx() {
			return []string{"Write it again: " + again}
		}
		return steps
	}
	if kv, _, err := readConf(filepath.Join(dir, "hep.conf")); err != nil {
		c.fix(dir+"/hep.conf is missing.", byHand("Create it as shown in step 2 under Servers, Connection steps.")...)
	} else {
		get := func(k string) (v string) {
			for _, x := range kv {
				if x.key == k {
					v = x.val
				}
			}
			return
		}
		off := false
		switch strings.ToLower(get("enabled")) {
		case "no", "false", "0", "off", "n", "f":
			off = true
		}
		if off || get("capture_address") != listen {
			c.fix(dir+"/hep.conf does not send to the agent.", byHand("It needs these two lines under [general]:", "enabled = yes", "capture_address = "+listen,
				"Then: sudo asterisk -rx 'module reload res_hep.so'")...)
		} else {
			hepOK = true
			c.ok("hep.conf sends to the agent.")
		}
	}
	if len(missing) > 0 {
		how := []string{}
		if !hepOK {
			how = append(how, "Fix hep.conf first.")
		}
		for _, m := range missing {
			how = append(how, "sudo asterisk -rx 'module load "+m+".so'")
		}
		c.fix("Asterisk has not loaded: "+strings.Join(missing, ", ")+". Without them no call data arrives.", how...)
	} else {
		c.ok("Asterisk has loaded the three HEP modules.")
	}

	// Loading by hand lasts until Asterisk restarts; modules.conf decides then.
	path := filepath.Join(dir, "modules.conf")
	kv, included, err := readConf(path)
	if err != nil {
		c.note("%s could not be read, so what happens after a restart of Asterisk is unknown.", path)
		return
	}
	auto, load, skip := true, map[string]bool{}, []confLine{}
	for _, x := range kv {
		name := strings.TrimSuffix(x.val, ".so")
		switch x.key {
		case "autoload":
			v := strings.ToLower(x.val)
			auto = v == "yes" || v == "true" || v == "1" || v == "on" || v == "y" || v == "t"
		case "load", "require", "preload", "preload-require":
			load[name] = true
		case "noload":
			for _, m := range modules {
				if m == name {
					skip = append(skip, x)
				}
			}
		}
	}
	if len(skip) > 0 {
		var names, edits []string
		for _, x := range skip {
			names = append(names, strings.TrimSuffix(x.val, ".so"))
			edits = append(edits, fmt.Sprintf("-e '%ds/^/;/'", x.line))
		}
		c.fix(path+" tells Asterisk to skip "+strings.Join(names, ", ")+". Call data would stop after its next restart.",
			"Comment those lines out (this keeps a copy as modules.conf.bak):", "sudo sed -i.bak "+strings.Join(edits, " ")+" "+path)
	}
	if !auto {
		var need []string
		for _, m := range modules {
			if !load[m] {
				need = append(need, m)
			}
		}
		if len(need) > 0 {
			how := []string{"Add these lines to its [modules] section:"}
			for _, m := range need {
				how = append(how, "load = "+m+".so")
			}
			c.fix(path+" loads only the modules it lists, and not "+strings.Join(need, ", ")+". Call data would stop after the next restart.", how...)
		} else if len(skip) == 0 {
			c.ok("The modules will load again after Asterisk restarts.")
		}
	} else if len(skip) == 0 {
		c.ok("The modules will load again after Asterisk restarts.")
	}
	if included {
		c.note("%s includes other files, which this check does not read.", path)
	}
}

type confLine struct {
	line     int
	key, val string
}

// readConf reads the "key = value" lines of an Asterisk configuration file.
func readConf(path string) (l []confLine, included bool, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	block := false // ;-- ... --; comments
	for i, s := range strings.Split(string(b), "\n") {
		if block {
			if j := strings.Index(s, "--;"); j >= 0 {
				block, s = false, s[j+3:]
			} else {
				continue
			}
		}
		if j := strings.Index(s, ";--"); j >= 0 && !strings.HasPrefix(s[j:], ";---") {
			block = !strings.Contains(s[j:], "--;")
		}
		s, _, _ = strings.Cut(s, ";")
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "#include") || strings.HasPrefix(s, "#tryinclude") || strings.HasPrefix(s, "#exec") {
			included = true
		}
		if k, v, ok := strings.Cut(s, "="); ok {
			l = append(l, confLine{i + 1, strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(strings.TrimPrefix(v, ">"))})
		}
	}
	return l, included, nil
}
