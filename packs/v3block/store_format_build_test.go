package v3block

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// shellRunner runs a command in a local bash: the by-build lookup's real
// shell (sha256sum, awk) over real build directories.
type shellRunner struct{ bash string }

func (r shellRunner) Run(ctx context.Context, cmd string) (string, string, int, error) {
	var out, errOut bytes.Buffer
	c := exec.CommandContext(ctx, r.bash, "-c", cmd)
	c.Stdout, c.Stderr = &out, &errOut
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), errOut.String(), ee.ExitCode(), nil
	}
	return out.String(), errOut.String(), 0, err
}

func (r shellRunner) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return r.Run(ctx, cmd)
}

// byBuildDir makes a build directory as build-bins.sh leaves it: a
// blockvolume stand-in answering -version with line, its SHA256SUMS line,
// and store.format when format is not "-" (an empty one is written empty).
func byBuildDir(t *testing.T, root, name, line, format string) string {
	t.Helper()
	d := filepath.Join(root, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\necho \"" + line + "\"\n")
	if err := os.WriteFile(filepath.Join(d, "blockvolume"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	sums := fmt.Sprintf("%x  blockvolume\n", sha256.Sum256(body))
	if err := os.WriteFile(filepath.Join(d, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
	if format != "-" {
		if err := os.WriteFile(filepath.Join(d, storeFormatFile), []byte(format+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.ToSlash(d)
}

// install copies a build's blockvolume over host's, as the upgrade's rename
// in place does.
func install(t *testing.T, from, host string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(from + "/blockvolume"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.FromSlash(host), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.FromSlash(host+"/blockvolume"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	return host + "/blockvolume"
}

// SW_STORE_FORMAT=by-build, over real build directories and a real shell:
// one run admits the old build's release binary and the new build's
// v1.1-marked binary, each launched from the same host path, each recorded
// with its own build's format; a binary whose build says v1.0 or nothing for
// a v1.1 marker, a binary in no build, a hash two builds list with different
// formats, a store.format that is not a format, and a run with no builds are
// each refused.
func TestStoreFormatByBuild(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, tool := range []string{"sha256sum", "awk", "head", "cut"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	noStandIns(t)
	t.Setenv(storeFormatEnv, storeFormatBuild)
	r := shellRunner{bash}
	root := t.TempDir()
	old := byBuildDir(t, root, "old", relLine, "-")
	nw := byBuildDir(t, root, "new", v11Line, "v1.1")
	host := filepath.ToSlash(filepath.Join(root, "host"))
	builds := []string{old, nw}
	start := func(bin string, builds []string) (map[string]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return startStoreFormat(ctx, r, bin, builds)
	}

	// Greens: the old build's release binary, then the new build's renamed
	// over it at the same path, in one run.
	bin := install(t, old, host)
	got, err := start(bin, builds)
	if err != nil || got["store_format"] != "" || got["store_format_build"] != old || got["version"] != relLine {
		t.Fatalf("green, the old build's release binary: %v %v", got, err)
	}
	if _, ok := got["store_format"]; !ok {
		t.Errorf("a by-build start of a release binary does not record its (empty) format: %v", got)
	}
	install(t, nw, host)
	got, err = start(bin, builds)
	if err != nil || got["store_format"] != "v1.1" || got["store_format_build"] != nw || got["version"] != v11Line {
		t.Fatalf("green, the new build's v1.1 binary renamed in place: %v %v", got, err)
	}
	// Green: two builds list the same hash and agree.
	same := byBuildDir(t, root, "same", v11Line, "v1.1")
	if got, err := start(bin, []string{old, nw, same}); err != nil || got["store_format"] != "v1.1" {
		t.Errorf("green, two builds that agree: %v %v", got, err)
	}
	// Green: an empty store.format is a release build.
	empty := byBuildDir(t, root, "empty", relLine+" x", "")
	if got, err := start(install(t, empty, root+"/h2"), []string{empty}); err != nil || got["store_format"] != "" || got["store_format_build"] != empty {
		t.Errorf("green, an empty store.format with a release binary: %v %v", got, err)
	}

	// Reds.
	reds := map[string]struct {
		bin    string
		builds []string
		diag   string
	}{
		"a v1.1 binary whose build says v1.0":             {install(t, byBuildDir(t, root, "v10", v11Line+" a", "v1.0"), root+"/h3"), []string{root + "/v10"}, "built for the draft v1.1 format"},
		"a v1.1 binary whose build says nothing (absent)": {install(t, byBuildDir(t, root, "none", v11Line+" b", "-"), root+"/h4"), []string{root + "/none"}, "is a lab build"},
		"a v1.1 binary whose build says nothing (empty)":  {install(t, byBuildDir(t, root, "blank", v11Line+" c", ""), root+"/h5"), []string{root + "/blank"}, "is a lab build"},
		"a release binary whose build says v1.1":          {install(t, byBuildDir(t, root, "rel11", relLine+" d", "v1.1"), root+"/h6"), []string{root + "/rel11"}, "is not built for it"},
		"a binary in no build directory":                  {install(t, byBuildDir(t, root, "stray", v11Line+" e", "v1.1"), root+"/h7"), builds, "in none of the run's builds"},
		"two builds disagree for the same hash":           {bin, []string{old, nw, byBuildDir(t, root, "other", v11Line, "v1.0")}, "ambiguous"},
		"a store.format that is not a format":             {install(t, byBuildDir(t, root, "v2", v11Line+" f", "v2"), root+"/h8"), []string{root + "/v2"}, `says "v2"`},
		"no builds configured":                            {bin, nil, "names no build directories"},
		"a binary that cannot be read":                    {root + "/h9/blockvolume", builds, "could not be read"},
	}
	for name, c := range reds {
		got, err := start(c.bin, c.builds)
		if err == nil || !strings.Contains(err.Error(), c.diag) {
			t.Errorf("%s: %v %v, want an error with %q", name, got, err, c.diag)
		}
	}

	// The one-format values are unchanged: a release binary in a run that
	// asks no format records nothing, whatever builds the run names.
	t.Setenv(storeFormatEnv, "")
	if got, err := start(install(t, old, root+"/h10"), builds); err != nil || got != nil {
		t.Errorf("a release run's start recorded %v (%v)", got, err)
	}
	t.Setenv(storeFormatEnv, "v1.1")
	if _, err := start(install(t, old, root+"/h11"), builds); err == nil || !strings.Contains(err.Error(), "is not built for it") {
		t.Errorf("v1.1 run, the release binary: %v", err)
	}
}

// The lookup's answer as the node gives it: the hash, then one line per
// build that lists it (its directory, a tab, its store.format).
func lookupAnswer(matches ...string) eqAnswer {
	return eqAnswer{out: strings.Repeat("a", 64) + "\n" + strings.Join(matches, "")}
}

const byBuilds = "/w/old /w/new"

// Every launch path of the pack takes the by-build format from the run's
// builds (config builds): v3_start_*, the kill start, the master restart, the
// many-volume attach and the declared engine's attach each refuse a binary
// in no build before anything launches, and launch one that is, recording
// its build's format.
func TestEveryLaunchPathChecksTheStoreFormatByBuild(t *testing.T) {
	noStandIns(t)
	t.Setenv(storeFormatEnv, storeFormatBuild)
	lookup := func(a eqAnswer) eqRule { return eqRule{"SHA256SUMS", []eqAnswer{a}} }
	none := lookup(lookupAnswer())
	newV11 := lookup(lookupAnswer("/w/new\tv1.1\n"))
	oldRel := lookup(lookupAnswer("/w/old\t\n"))
	masterV11 := eqRule{"-version", []eqAnswer{{out: "blockmaster revision=1 LAB BUILD(swblock_v11_format)\n"}}}
	masterRel := eqRule{"-version", []eqAnswer{{out: "blockmaster revision=1\n"}}}
	asked := func(calls []string) bool {
		for _, c := range calls {
			if strings.Contains(c, "SHA256SUMS") && strings.Contains(c, "for d in /w/old /w/new;") {
				return true
			}
		}
		return false
	}
	resultHas := func(recs []tr.HistoryRecord, k, v string) bool {
		for _, rec := range recs {
			if rec.Result[k] == v {
				return true
			}
		}
		return false
	}

	// v3_start_*: the run's builds as the handlers read them (runBuilds of
	// the action's context), refused before anything launches.
	{
		node := &eqNode{rules: []eqRule{none, masterV11}, n: make([]int, 2)}
		actx := &tr.ActionContext{Vars: map[string]string{"work": "/w", buildsVar: "{{work}}/old {{work}}/new"}}
		_, err := startStoreFormat(context.Background(), node, "/w/bin/blockmaster", runBuilds(actx))
		if err == nil || !strings.Contains(err.Error(), "in none of the run's builds") || !asked(node.calls) || launched(node.calls, "-version") {
			t.Errorf("the run's builds (config, templated) as v3_start_* reads them: %v %v", err, node.calls)
		}
	}

	// The kill start of the blockmaster.
	killStart := func(rules []eqRule) eqRun {
		p := faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv}
		mk, _ := json.Marshal(p)
		c := eqCase{name: "k1", params: map[string]string{"process": "blockmaster", "attempts": "1"},
			vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok", "master": "127.0.0.1:21003", buildsVar: byBuilds}), vols: faultVols(false), rules: rules}
		return runEq(t, v3OpKillStarting, c, false)
	}
	ks := killStart(append([]eqRule{none, masterV11}, masterRules(seen("ready", "T", "800", "/w/bin/blockmaster", "false", "4", "0"))...))
	done := killStartComplete(t, ks)
	detail, _ := done.Result["detail"].(string)
	if done.Outcome != tr.OutcomeRefused || !strings.Contains(detail, "in none of the run's builds") || launched(ks.calls, "/own.sh spawn") || !asked(ks.calls) {
		t.Errorf("kill start of a blockmaster in no build: %+v (launched %v)", done, launched(ks.calls, "/own.sh spawn"))
	}
	ks = killStart(append([]eqRule{newV11, masterV11}, masterRules(seen("ready", "T", "800", "/w/bin/blockmaster", "false", "4", "0"))...))
	if !launched(ks.calls, "/own.sh spawn") || !resultHas(ks.records, "store_format_build", "/w/new") {
		t.Errorf("kill start of the new build's v1.1 blockmaster: not launched or not recorded: %v", ks.records)
	}

	// The master restart, from a swapped binary.
	mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
	restart := func(look, version eqRule) eqRun {
		rules := []eqRule{look, version,
			{"/proc/77", []eqAnswer{{out: "absent\n"}}},
			{"cat /w/owned", []eqAnswer{{out: masterLedger}}},
			{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		}
		c := eqCase{name: "restart", params: map[string]string{"process": "blockmaster", "ready_seconds": "1", "swap_bin_dir": "/w/new"},
			vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok", buildsVar: byBuilds}), vols: faultVols(false), rules: rules}
		return runEq(t, v3OpRestart, c, false)
	}
	if r := restart(none, masterV11); launched(r.calls, "/own.sh spawn") || !asked(r.calls) {
		t.Errorf("restart of a blockmaster in no build launched it: %v", r.calls)
	}
	if r := restart(oldRel, masterRel); !launched(r.calls, "/own.sh spawn") || !resultHas(r.records, "store_format_build", "/w/old") {
		t.Errorf("restart of the old build's release blockmaster: not launched or not recorded: %v %v", r.calls, r.records)
	}

	// The many-volume attach (vsBegin reads the run's builds).
	actx := &tr.ActionContext{Vars: map[string]string{buildsVar: byBuilds, volSetVar: `{"bin":"/w/bin","root":"/w/root"}`},
		Nodes: map[string]tr.NodeRunner{"host": &infra.Node{}}}
	_, s, err := vsBegin(actx, tr.Action{Node: "host"}, "v3_vs_attach")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.builds, " ") != byBuilds {
		t.Fatalf("the volume set's builds %v, want %s", s.builds, byBuilds)
	}
	v := &vsVolume{Name: "v001", LayoutID: eqLayout, Hosts: vsSpecHosts(30000, 1, "v001")}
	node := &eqNode{rules: []eqRule{{"mkdir -p", []eqAnswer{{}}}, none, {"-version", []eqAnswer{{out: v11Line + "\n"}}}, {"setsid", []eqAnswer{{out: "99\n"}}}}, n: make([]int, 4)}
	o := s.attach(context.Background(), node, v, 0, time.Second)
	if o.Result != "refused" || !strings.Contains(o.Detail, "in none of the run's builds") || launched(node.calls, "setsid") || !asked(node.calls) {
		t.Errorf("many-volume attach of a blockvolume in no build: %+v (calls %v)", o, node.calls)
	}
	node = &eqNode{rules: []eqRule{{"mkdir -p", []eqAnswer{{}}}, newV11, {"-version", []eqAnswer{{out: v11Line + "\n"}}}, {"setsid", []eqAnswer{{code: 1, errOut: "no exec"}}}}, n: make([]int, 4)}
	o = s.attach(context.Background(), node, v, 0, time.Second)
	if !launched(node.calls, "setsid") || o.Checked["store_format"] != "v1.1" || o.Checked["store_format_build"] != "/w/new" {
		t.Errorf("many-volume attach of the new build's blockvolume: %+v", o)
	}

	// The declared engine's attach (through the executor's BeforeStart).
	attach := func(look, version eqRule) eqRun {
		dc := eqCase{name: "declared", params: map[string]string{"volume": "v1"}, vars: map[string]string{buildsVar: byBuilds}, vols: eqVolumes(), rules: []eqRule{
			look, version, {"setsid sh -c", []eqAnswer{{out: "5555\n"}}}, {"ss -Hltnp", []eqAnswer{{}}}, {"mkdir -p", []eqAnswer{{}}},
		}}
		return runEq(t, blockActions.Handler("v3_op_attach"), dc, true)
	}
	if dr := attach(none, eqRule{"-version", []eqAnswer{{out: v11Line + "\n"}}}); launched(dr.calls, "setsid sh -c") || !asked(dr.calls) {
		t.Errorf("the declared attach launched a blockvolume in no build: %v", dr.calls)
	}
	if dr := attach(oldRel, eqRule{"-version", []eqAnswer{{out: relLine + "\n"}}}); !launched(dr.calls, "setsid sh -c") || !resultHas(dr.records, "store_format_build", "/w/old") {
		t.Errorf("the declared attach of the old build's release blockvolume: not launched or not recorded: %v", dr.calls)
	}
}
