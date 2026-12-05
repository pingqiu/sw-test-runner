package v3block

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The rule (DAG F5): the block pack touches only its own run's kernel NVMe
// state. A teardown deletes the controllers of the run's own NQN prefix
// (m0-own.sh teardown), a disconnect names one subsystem (-n); no code path
// of the block pack can disconnect every controller of the host, which
// would cut every other run's guests. The generic actions that do
// (nvme_disconnect_all, nvme_cleanup, cleanup with nvme_disconnect) stay
// registered for other suites; no block scenario may name them.

var (
	disconnectAll  = regexp.MustCompile(`disconnect-all`)
	disconnectNoN  = regexp.MustCompile(`\bnvme\s+disconnect\s+(\S+)`)
	allDisconnects = map[string]bool{"nvme_disconnect_all": true, "nvme_cleanup": true}
)

// disconnectFindings lists the lines of a file's text that could
// disconnect controllers that are not one named subsystem.
func disconnectFindings(name, text string) []string {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		if disconnectAll.MatchString(line) {
			out = append(out, name+":"+strconv.Itoa(i+1)+": disconnect-all")
		}
		for _, m := range disconnectNoN.FindAllStringSubmatch(line, -1) {
			if tok := strings.Trim(m[1], "`'\"),;"); tok != "-n" && tok != "--nqn" {
				out = append(out, name+":"+strconv.Itoa(i+1)+": nvme disconnect without -n")
			}
		}
	}
	return out
}

// scenarioFindings lists a block scenario's actions that disconnect more
// than one named subsystem.
func scenarioFindings(name string, s *tr.Scenario) []string {
	var out []string
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if allDisconnects[a.Action] || (a.Action == "cleanup" && a.Params["nvme_disconnect"] == "true") {
				out = append(out, name+": phase "+ph.Name+": action "+a.Action)
			}
		}
	}
	return out
}

func TestNoBlockCodePathDisconnectsEveryController(t *testing.T) {
	var files []string
	for _, g := range []string{"*.go", "product/*.json", "scripts/*.py", "../../declared/*.go", "../../scenarios/v3block/*.sh", "../../scenarios/v3block/*.yaml"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	var bad []string
	scenarios := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		bad = append(bad, disconnectFindings(f, string(b))...)
		if strings.HasSuffix(f, ".yaml") {
			s, err := tr.ParseFile(f)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			scenarios++
			bad = append(bad, scenarioFindings(f, s)...)
		}
	}
	if scenarios == 0 || len(files) < 20 {
		t.Fatalf("the rule read %d files and %d scenarios: the globs found too little", len(files), scenarios)
	}
	if len(bad) > 0 {
		t.Fatalf("a block code path can disconnect controllers that are not one named subsystem:\n%s", strings.Join(bad, "\n"))
	}
	// The teardown deletes only the run's own prefix, and refuses one that
	// is not run-scoped.
	own, err := os.ReadFile(ownScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`case "$prefix" in nqn.*-) ;; *) die "NQN prefix $prefix is not run-scoped"`, `case "$q" in "$prefix"*) echo 1 > "$d/delete_controller"`} {
		if !strings.Contains(string(own), want) {
			t.Errorf("m0-own.sh teardown no longer holds %q", want)
		}
	}
}

// The rule's own red controls: each way of disconnecting everything is
// found; a disconnect that names its subsystem, and a message that names
// the command, are not.
func TestDisconnectRuleCatchesEachForm(t *testing.T) {
	for _, red := range []string{"nvme disconnect-all", "sudo nvme disconnect -d /dev/nvme0", "x; nvme disconnect $(ls)"} {
		if len(disconnectFindings("f", red)) == 0 {
			t.Errorf("not caught: %q", red)
		}
	}
	for _, green := range []string{`nvme disconnect -n "$nqn"`, "nvme disconnect --nqn x", `"nvme disconnect: exit {{exit}}"`} {
		if got := disconnectFindings("f", green); len(got) != 0 {
			t.Errorf("a named disconnect flagged: %q %v", green, got)
		}
	}
	s := &tr.Scenario{Phases: []tr.Phase{{Name: "teardown", Actions: []tr.Action{{Action: "nvme_cleanup"}, {Action: "cleanup", Params: map[string]string{"nvme_disconnect": "true"}}, {Action: "nvme_disconnect_all"}}}}}
	if got := scenarioFindings("s", s); len(got) != 3 {
		t.Errorf("scenario actions caught %v, want all 3", got)
	}
}

// ownScriptPath is m0-own.sh, from this package's directory.
const ownScriptPath = "../../scenarios/v3block/m0-own.sh"
