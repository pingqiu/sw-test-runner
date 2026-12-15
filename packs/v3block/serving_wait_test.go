package v3block

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// servingWaitScenarios are the scenarios whose master phase starts
// blockmaster with a plaintext loopback listener and then calls it: L-6,
// L-7, L-8 and the soaks.
var servingWaitScenarios = []string{"l6-failover-storm", "l7-capacity-storm", "l8-snapshot-storm", "soak", "soak-24h", "g5-soak"}

// servingWaitCmd is the master phase's serving wait (L-3's, without its
// mutual-TLS line: these scenarios' listener is plaintext on loopback).
// Listening is not serving: blockmaster accepts connections before it
// answers. v3ctl resolve of a volume not created yet answers refused
// (NotFound, exit 1) once it serves; a transport failure is unknown (exit 3)
// and is retried, each call clamped to the time left, an answer after the
// bound refused.
const servingWaitCmd = `set -u
end=$(( $(date +%s) + BOUND ))
while :; do
  left=$(( end - $(date +%s) ))
  [ "$left" -gt 0 ] || { echo "blockmaster did not answer within $BOUND s: $(tail -c 300 "$WORK/log/serve-wait.json" 2>/dev/null)" >&2; exit 1; }
  call=$left; [ "$call" -gt 10 ] && call=10
  "$WORK/bin/v3ctl" resolve --master 127.0.0.1:$MP --volume v001 --timeout "${call}s" > "$WORK/log/serve-wait.json" 2>&1; rc=$?
  [ "$(date +%s)" -lt "$end" ] || { echo "blockmaster answered (exit $rc) after the $BOUND s bound: refused" >&2; exit 1; }
  case $rc in 0|1) echo "blockmaster serves (v3ctl resolve exit $rc)"; exit 0 ;; esac
  left=$(( end - $(date +%s) )); pause=2; [ "$left" -lt "$pause" ] && pause=$left
  [ "$pause" -gt 0 ] && sleep "$pause"
done`

func servingWaitScenario(t *testing.T, name string) *tr.Scenario {
	t.Helper()
	s, err := tr.ParseFile(filepath.Join("..", "..", "scenarios", "v3block", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// masterSpawn is the master phase and the index of its blockmaster spawn.
func masterSpawn(t *testing.T, name string, s *tr.Scenario) (tr.Phase, int) {
	t.Helper()
	for _, ph := range s.Phases {
		if ph.Name != "master" {
			continue
		}
		for i, a := range ph.Actions {
			if strings.Contains(a.Params["cmd"], `"$WORK/bin/blockmaster"`) {
				return ph, i
			}
		}
		t.Fatalf("%s: the master phase starts no blockmaster", name)
	}
	t.Fatalf("%s: no master phase", name)
	return tr.Phase{}, -1
}

// Listening is not serving: in each of these scenarios the action right
// after blockmaster's spawn is the serving wait, before anything calls the
// master (a create, the format level). One command for all of them.
func TestMasterPhasesWaitUntilBlockmasterServes(t *testing.T) {
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		if i+1 >= len(ph.Actions) {
			t.Errorf("%s: nothing after the blockmaster spawn: no serving wait", name)
			continue
		}
		w := ph.Actions[i+1]
		if w.Action != "exec" || strings.TrimSpace(w.Params["cmd"]) != servingWaitCmd {
			t.Errorf("%s: the action after the blockmaster spawn is %s %q, want the serving wait", name, w.Action, firstLine(w.Params["cmd"]))
			continue
		}
		for k, want := range map[string]string{"timeout": "4m", "env.WORK": "{{ work }}", "env.MP": "{{ master_port }}", "env.BOUND": "180"} {
			got := w.Params[k]
			if k == "timeout" {
				got = w.Timeout
			}
			if got != want {
				t.Errorf("%s: serving wait %s = %q, want %q", name, k, got, want)
			}
		}
	}
}

// spawnLine is the blockmaster command of a spawn exec: from the binary to
// the end of its line, continuations joined (a later line, such as L-6's
// relays, is another command).
func spawnLine(cmd string) string {
	i := strings.Index(cmd, `"$WORK/bin/blockmaster"`)
	if i < 0 {
		return ""
	}
	rest := cmd[i:]
	for j := 0; j < len(rest); j++ {
		if rest[j] == '\n' && (j == 0 || rest[j-1] != '\\') {
			return rest[:j]
		}
	}
	return rest
}

// launchFlags are the flags each scenario's blockmaster must receive: every
// one of them reaches the product only if flag parsing has not stopped
// before it.
func launchFlags(name string) []string {
	want := []string{"--listen", "--authority-store", "--lifecycle-store", "--cluster-spec", "--expected-slots-per-volume", "--workspace-rpc", "--chunk-filer", "--chunk-path"}
	switch name {
	case "l6-failover-storm", "l7-capacity-storm", "l8-snapshot-storm":
		want = append(want, "--chunk-collection", "--chunk-replication")
	case "soak-24h":
		want = append(want, "--workspace-max-clock-skew")
	}
	return want
}

// blockmasterFlagKinds is the kind of each blockmaster flag a scenario may
// pass, as the product declares it (cmd/blockmaster/main.go and the chunk
// store's flags): true for a boolean, which takes no following token, false
// for a flag that takes a value. A flag missing here is refused: add it with
// its declared kind.
var blockmasterFlagKinds = map[string]bool{
	"workspace-rpc": true, "insecure-external-bind": true, "failback-runtime-rpc": true,
	"strict-journal-isolation": true, "frontend-publication-runtime-http": true, "version": true,
	"listen": false, "authority-store": false, "lifecycle-store": false, "cluster-spec": false,
	"tls-cert": false, "tls-key": false, "tls-client-ca": false, "role-file": false, "audit-log": false,
	"expected-slots-per-volume": false, "workspace-max-clock-skew": false, "status-listen": false,
	"log-level": false, "topology": false, "freshness-window": false, "pending-grace": false,
	"chunk-filer": false, "chunk-path": false, "chunk-collection": false, "chunk-replication": false,
}

// parseBlockmasterArgv parses argv as Go's flag package does: "-f" or "--f";
// a boolean takes no following token (only "=value"); any other flag takes
// "=value" or the next token, whatever it is; parsing stops at "--" or at the
// first token that is not a flag, and nothing may follow there.
func parseBlockmasterArgv(argv []string) (map[string]string, error) {
	val := map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" || len(a) < 2 || a[0] != '-' {
			if a == "--" {
				i++
			}
			if i < len(argv) {
				return nil, fmt.Errorf("argument %q at %d is not a flag: flag parsing stops there, the flags after it (%q) are not applied", argv[i], i, argv[i+1:])
			}
			break
		}
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		v, inline := "", false
		if k := strings.IndexByte(name, '='); k >= 0 {
			name, v, inline = name[:k], name[k+1:], true
		}
		isBool, known := blockmasterFlagKinds[name]
		switch {
		case !known:
			return nil, fmt.Errorf("flag %q at %d is not in the table of blockmaster's flags", a, i)
		case isBool && !inline:
			v = "true"
		case !isBool && !inline:
			if i+1 >= len(argv) {
				return nil, fmt.Errorf("flag %q at %d needs a value", a, i)
			}
			i++
			v = argv[i]
		}
		val["--"+name] = v
	}
	return val, nil
}

// checkLaunchedArgv judges blockmaster's argv as the product parses it: it
// parses whole (parseBlockmasterArgv), a listener off loopback carries the
// four mutual-TLS flags (the product refuses a plaintext one there), and
// every wanted flag reaches the product.
func checkLaunchedArgv(argv []string, want ...string) error {
	if argv == nil {
		return fmt.Errorf("no blockmaster command")
	}
	val, err := parseBlockmasterArgv(argv)
	if err != nil {
		return err
	}
	listen := val["--listen"]
	host := listen
	if k := strings.LastIndex(listen, ":"); k >= 0 {
		host = listen[:k]
	}
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		for _, f := range []string{"--tls-cert", "--tls-key", "--tls-client-ca", "--role-file"} {
			if val[f] == "" {
				return fmt.Errorf("--listen %s is off loopback without %s: the product refuses a plaintext control listener there", listen, f)
			}
		}
	}
	for _, f := range want {
		if _, ok := val[f]; !ok {
			return fmt.Errorf("%s does not reach blockmaster's argv", f)
		}
	}
	return nil
}

// The stray-token negatives: a continuation lost to a literal backslash-n
// leaves the positional token n in the argv (bash drops the backslash), and
// Go's flag parsing stops there. Before and after a boolean flag alike.
var strayArgv = map[string]string{
	"before a value flag": `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --authority-store a --lifecycle-store l --cluster-spec c \n --expected-slots-per-volume 1 --workspace-rpc --chunk-filer f --chunk-path p --chunk-collection "" --chunk-replication 000`,
	"after the boolean":   `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --authority-store a --lifecycle-store l --cluster-spec c --expected-slots-per-volume 1 --workspace-rpc \n --chunk-filer f --chunk-path p --chunk-collection "" --chunk-replication 000`,
}

// The launched argv, read from the scenario text: each scenario's
// blockmaster command parses as the product parses it (no stray positional
// argument that stops flag parsing, no plaintext listener off loopback), and
// carries the flags the run needs.
func TestMasterPhasesLaunchBlockmasterAsTheProductAccepts(t *testing.T) {
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		if err := checkLaunchedArgv(blockmasterArgv(spawnLine(ph.Actions[i].Params["cmd"])), launchFlags(name)...); err != nil {
			t.Errorf("%s: the blockmaster command: %v", name, err)
		}
	}
	for what, cmd := range strayArgv {
		if err := checkLaunchedArgv(blockmasterArgv(spawnLine(cmd)), launchFlags("l8-snapshot-storm")...); err == nil || !strings.Contains(err.Error(), "not a flag") {
			t.Errorf("a literal backslash-n %s: %v; want refused", what, err)
		}
	}
}
