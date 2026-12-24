package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckFindsSkippedModules(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) { os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600) }
	pbx := ""
	run := func(loaded string) string {
		var out bytes.Buffer
		c := &Check{Out: &out, Units: dir, Conf: dir, PBX: pbx, Run: func(name string, args ...string) (string, error) {
			switch a := strings.Join(args, " "); {
			case name == "systemctl":
				return "active\n", nil
			case strings.HasSuffix(a, "core show version"):
				return "Asterisk 22.11.0 built by pi\n", nil
			case strings.HasSuffix(a, "core show settings"):
				return "  Configuration directory:     " + dir + "\n", nil
			}
			return loaded, nil
		}}
		c.All()
		return out.String()
	}
	write("trunkline-agent.service", "[Service]\nExecStart=/usr/local/bin/trunkline agent -server http://127.0.0.1:1 -pin ab\n")
	write("agent.env", "TRUNKLINE_KEY=k\n")
	write("hep.conf", "[general]\nenabled = yes\ncapture_address = 127.0.0.1:9060 ; the agent\n")
	all := "res_hep.so  HEPv3 API  2  Running  extended\nres_hep_pjsip.so  PJSIP  0  Running  extended\nres_hep_rtcp.so  RTCP  0  Running  extended\n"

	write("modules.conf", "[modules]\nautoload=yes\n;noload = res_hep.so\nnoload => res_hep_pjsip.so\n;--\nnoload = res_hep.so\n--;\nnoload = res_hep_rtcp\n")
	if s := run(all); !strings.Contains(s, "skip res_hep_pjsip, res_hep_rtcp.") || !strings.Contains(s, "sed -i.bak -e '4s/^/;/' -e '8s/^/;/' "+dir) {
		t.Error(s)
	}
	write("modules.conf", "[modules]\nautoload = no\nload = res_hep.so\n")
	if s := run(all); !strings.Contains(s, "not res_hep_pjsip, res_hep_rtcp") {
		t.Error(s)
	}
	write("modules.conf", "[modules]\nautoload = yes\n")
	if s := run(all); !strings.Contains(s, "will load again") || !strings.Contains(s, "three HEP modules") || !strings.Contains(s, "1 to fix") { // only the unreachable server
		t.Error(s)
	}
	write("hep.conf", "[general]\nenabled = no\n")
	pbx = filepath.Join(dir, "hep.conf") // any file that exists: FreePBX is here
	if s := run(all); !strings.Contains(s, "hep.conf does not send") || !strings.Contains(s, again) || strings.Contains(s, "capture_address") {
		t.Error(s)
	}
	pbx = ""
	if s := run(strings.Replace(all, "0  Running", "0  Not Running", 1)); !strings.Contains(s, "hep.conf does not send") || !strings.Contains(s, "not loaded: res_hep_pjsip.") {
		t.Error(s)
	}
}

func TestCheckKamailio(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) { os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600) }
	run := func(status string) string {
		var out bytes.Buffer
		c := &Check{Out: &out, Units: dir, Conf: dir, Run: func(name string, args ...string) (string, error) {
			switch name {
			case "systemctl":
				return "active\n", nil
			case "ps":
				return "/usr/sbin/kamailio -DD -P /run/kamailio.pid -f " + dir + "/kamailio.cfg -m 64\n", nil
			case "kamcmd":
				return status, nil
			}
			return "", os.ErrNotExist
		}}
		c.All()
		return out.String()
	}
	write("trunkline-agent.service", "[Service]\nExecStart=/usr/local/bin/trunkline agent -server http://127.0.0.1:1\n")
	good := "loadmodule \"siptrace.so\"\nmodparam(\"siptrace\", \"trace_mode\", 1)\nmodparam(\"siptrace\", \"hep_mode_on\", 1)\nmodparam(\"siptrace\", \"hep_version\", 3)\nmodparam(\"siptrace\", \"duplicate_uri\", \"sip:127.0.0.1:9060\")\n"
	write("kamailio.cfg", "include_file \"trace.cfg\"\n")
	write("trace.cfg", good)
	if s := run("Enabled\n"); !strings.Contains(s, "sends to the agent") || !strings.Contains(s, "Tracing is on") || !strings.Contains(s, "1 to fix") || strings.Contains(s, "Asterisk") { // only the unreachable server
		t.Error(s)
	}
	for _, x := range []struct{ cfg, status, want string }{
		{"#" + strings.ReplaceAll(good, "\n", "\n#"), "error: 500 - command siptrace.status not found", "does not send SIP"},
		{strings.Replace(good, "127.0.0.1", "10.1.1.1", 1), "Enabled", "sends SIP to 10.1.1.1:9060"},
		{strings.Replace(good, "\"hep_version\", 3", "\"hep_version\", 2", 1), "Enabled", "HEP version 3"},
		{strings.Replace(good, "trace_mode", "trace_flag", 1), "Enabled", "no trace_mode"},
		{good, "Disabled", "Tracing is off"},
		{good, "error: 500 - command siptrace.status not found", "does not have the siptrace module yet"},
	} {
		write("trace.cfg", x.cfg)
		if s := run(x.status); !strings.Contains(s, x.want) || !strings.Contains(s, "2 to fix") {
			t.Errorf("want %q:\n%s", x.want, s)
		}
	}
	write("trunkline-agent.service", "[Service]\nExecStart=/usr/local/bin/trunkline agent -server http://127.0.0.1:1 -sniff 5060\n")
	write("trace.cfg", "")
	if s := run(""); !strings.Contains(s, "kamailio.cfg needs no change") || !strings.Contains(s, "1 to fix") {
		t.Error(s)
	}
}
