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
