package v3block

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// bashSpecialVars are the names bash manages itself. An exec step's
// env.NAME reaches its command as a NAME=value prefix run by bash; for
// these names bash drops or overrides the value (GROUPS is a read-only
// array: the assignment is discarded), so the step sees no value or the
// shell's, never the scenario's. L-6's guard read cut_groups as GROUPS and
// stopped on its first real run (sh: GROUPS: parameter not set).
var bashSpecialVars = map[string]bool{
	"BASHOPTS": true, "BASHPID": true, "BASH_ALIASES": true, "BASH_ARGC": true, "BASH_ARGV": true,
	"BASH_ARGV0": true, "BASH_CMDS": true, "BASH_COMMAND": true, "BASH_LINENO": true, "BASH_SOURCE": true,
	"BASH_SUBSHELL": true, "BASH_VERSINFO": true, "BASH_VERSION": true, "COLUMNS": true, "COMP_WORDS": true,
	"DIRSTACK": true, "EPOCHREALTIME": true, "EPOCHSECONDS": true, "EUID": true, "FUNCNAME": true,
	"GROUPS": true, "HISTCMD": true, "HOSTNAME": true, "HOSTTYPE": true, "IFS": true, "LINENO": true,
	"MACHTYPE": true, "OLDPWD": true, "OPTARG": true, "OPTIND": true, "OSTYPE": true, "PIPESTATUS": true,
	"PPID": true, "PWD": true, "RANDOM": true, "SECONDS": true, "SHELLOPTS": true, "SHLVL": true,
	"SRANDOM": true, "UID": true,
}

var envKey = regexp.MustCompile(`(?m)^\s*env\.([A-Za-z_][A-Za-z0-9_]*)\s*:`)

// No scenario passes a step value through a name bash manages.
func TestNoScenarioEnvUsesABashSpecialVariable(t *testing.T) {
	var files []string
	for _, g := range []string{"../../scenarios/*.yaml", "../../scenarios/*/*.yaml"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 10 {
		t.Fatalf("found %d scenario files: the glob is wrong", len(files))
	}
	var bad []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range envKey.FindAllStringSubmatch(string(b), -1) {
			if bashSpecialVars[m[1]] {
				bad = append(bad, filepath.ToSlash(strings.TrimPrefix(f, "../../"))+": env."+m[1])
			}
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("exec env names bash manages (the step never sees the scenario's value):\n  %s", strings.Join(bad, "\n  "))
	}
}

// The control: the check finds a special name and passes ordinary ones.
func TestBashSpecialEnvCheckFindsGROUPS(t *testing.T) {
	src := "      - action: exec\n        env.GROUPS: \"2\"\n        env.NGROUPS: \"2\"\n"
	var got []string
	for _, m := range envKey.FindAllStringSubmatch(src, -1) {
		if bashSpecialVars[m[1]] {
			got = append(got, m[1])
		}
	}
	if len(got) != 1 || got[0] != "GROUPS" {
		t.Errorf("found %v, want [GROUPS]", got)
	}
}
