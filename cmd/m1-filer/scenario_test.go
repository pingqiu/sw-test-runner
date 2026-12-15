package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const m1Scenario = "../../scenarios/m1/m1-filer.yaml"

// The M1 scenario through the real engine with recording handlers: it
// loads, every parameter resolves, and its steps are, in order, the run
// plan, the claim and preflight, the driver's build, weed's start, the
// ladder, the cold point, the delete, the teardown and the table; the smoke
// is the same scenario with the ladder and sample sizes set by env.
func TestM1ScenarioSteps(t *testing.T) {
	for _, smoke := range []bool{false, true} {
		s, err := tr.ParseFile(m1Scenario)
		if err != nil {
			t.Fatal(err)
		}
		s.Env["runner_src"], s.Env["weed"], s.Env["product_src"] = "/runner", "/bin/weed", "/product"
		s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
		if smoke {
			s.Env["ladder"], s.Env["per_volume"], s.Env["lookups"] = "100000 300000", "100000", "10000"
		}
		var mu sync.Mutex
		var steps []string
		var bad []string
		envOf := map[string]map[string]string{}
		handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
			mu.Lock()
			defer mu.Unlock()
			for k, v := range a.Params {
				if strings.Contains(v, "{{") {
					bad = append(bad, fmt.Sprintf("%s %s=%q", a.Action, k, v))
				}
			}
			name := a.Action
			if a.Action == "exec" {
				f := strings.Fields(a.Params["cmd"])
				switch {
				case len(f) >= 3 && f[1] == `"$M1"`:
					name = "m1 " + f[2]
					envOf[f[2]] = a.Params
				case len(f) >= 3 && f[1] == `"$OWN"`:
					name = "own " + f[2]
				case strings.Contains(a.Params["cmd"], "m1-table.py") || strings.Contains(a.Params["cmd"], `"$TABLE"`):
					name = "table"
				case strings.Contains(a.Params["cmd"], "PB + 5"):
					name = "metrics port"
					steps = append(steps, name)
					return map[string]string{"value": "23005"}, nil
				case strings.Contains(a.Params["cmd"], "weed-filer"):
					name = "weed"
				}
			}
			steps = append(steps, name)
			return map[string]string{"value": "ok"}, nil
		}
		r := tr.NewRegistry()
		for _, n := range []string{"exec", "collect_path", "v3_run_plan"} {
			r.RegisterFunc(n, tr.TierCore, handler)
		}
		actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "nqn_prefix": "nqn.x-", "slots": "23", "listeners": "-/127.0.0.1/23000",
			"netns_name": "cut-x", "weed_master_port": "23000", "weed_volume_port": "23001", "weed_filer_port": "23002",
			"weed_master_grpc_port": "33000", "weed_volume_grpc_port": "33001", "weed_filer_grpc_port": "33002"}, Log: func(string, ...interface{}) {}}
		res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
		if res.Status != tr.StatusPass {
			t.Fatalf("status %s error %q", res.Status, res.Error)
		}
		for _, b := range bad {
			t.Error(b)
		}
		want := []string{"v3_run_plan", "metrics port", "own claim", "own preflight", "m1 build", "weed", "m1 ladder", "m1 cold", "m1 delete", "own teardown", "table", "collect_path", "collect_path"}
		if strings.Join(steps, "\n") != strings.Join(want, "\n") {
			t.Fatalf("steps:\n%s\nwant:\n%s", strings.Join(steps, "\n"), strings.Join(want, "\n"))
		}
		if b := envOf["build"]; b["env.SRC"] != "/product" || b["env.RUNNER"] != "/runner" {
			t.Errorf("build env: %v", b)
		}
		l := envOf["ladder"]
		wantLadder := map[bool]string{false: "1000000 3000000 10000000 30000000", true: "100000 300000"}[smoke]
		if l["env.LADDER"] != wantLadder || l["env.FILER_GRPC"] != "127.0.0.1:33002" || l["env.FILER_METRICS"] != "127.0.0.1:23005" || l["env.SEED"] == "" {
			t.Errorf("smoke=%v ladder env: %v", smoke, l)
		}
		if c := envOf["cold"]; c["env.COLD_MEMORY_MAX"] != "2G" || c["env.COLD_EVICT"] != "true" || c["env.LADDER"] != wantLadder {
			t.Errorf("cold env: %v", c)
		}
		if d := envOf["delete"]; d["env.DELETE_WAIT"] != "600" || d["env.DELETE_ON"] != "uncapped" {
			t.Errorf("delete env: %v", d)
		}
	}
}

// m1-filer.sh drives the driver in the ruled order, with a recording stand-in
// for the driver binary: the ladder is ready, then fill and measure at each
// N; the delete (on the running filer, delete_on capped) measures predelete,
// deletes, and measures twice after; the cold step refuses before stopping
// anything when no filer of the run is recorded.
func TestM1ScriptSequence(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	work := t.TempDir()
	for _, d := range []string{"bin", "m1"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(work, "calls")
	fake := "#!/bin/sh\necho \"$*\" >> '" + filepath.ToSlash(calls) + "'\n"
	if err := os.WriteFile(filepath.Join(work, "bin", "m1-filer"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "owned"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs(filepath.Join("..", "..", "scenarios", "m1", "m1-filer.sh"))
	env := append(os.Environ(), "LADDER=100 300", "SEED=s", "PER_VOLUME=100", "FILL_C=4", "CREATE_SAMPLE=10", "CONCS=1,64",
		"LOOKUPS=5", "UPDATES_PER_VOLUME=2", "STALE_EVERY=1000", "LIST_PAGES=1", "LIST_FULL=1", "RAND_SEED=1", "WEED=/bin/weed",
		"FILER_GRPC=127.0.0.1:1", "FILER_METRICS=127.0.0.1:2", "VOLUME_HTTP=127.0.0.1:3", "DELETE_ON=capped", "DELETE_VOLUME=0",
		"DELETE_WAIT=0", "COLD_MEMORY_MAX=2G", "COLD_EVICT=true", "PROC="+filepath.ToSlash(t.TempDir()))
	runScript := func(args ...string) (string, error) {
		cmd := exec.Command(bash, append([]string{filepath.ToSlash(script)}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	w := filepath.ToSlash(work)
	if out, err := runScript("ladder", w); err != nil {
		t.Fatalf("ladder: %v %s", err, out)
	}
	if out, err := runScript("delete", w, "tok", "/no/own.sh"); err != nil {
		t.Fatalf("delete: %v %s", err, out)
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(l)
		phase, point, extra := f[1], f[3], ""
		for i, x := range f {
			switch x {
			case "--target", "--n", "--volume":
				extra += " " + x + "=" + f[i+1]
			}
		}
		got = append(got, phase+" "+point+extra)
		if !strings.Contains(l, "--seed s") || !strings.Contains(l, "--history "+w+"/m1/history.jsonl") || !strings.Contains(l, "--filer-store-dir "+w+"/weed/f") {
			t.Errorf("driver call without the run's history, seed or store dir: %s", l)
		}
	}
	want := []string{"ready ready", "fill n100 --target=100", "measure n100 --n=100", "fill n300 --target=300", "measure n300 --n=300",
		"measure predelete --n=300", "delete delete --volume=0", "measure postdelete-0m --n=300", "measure postdelete-10m --n=300"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("driver calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	out, err := runScript("cold", w, "tok", "/no/own.sh")
	if err == nil || !(strings.Contains(out, "no systemd-run") || strings.Contains(out, "no running weed-filer")) {
		t.Fatalf("cold with no recorded filer: %v %s", err, out)
	}
	if b2, _ := os.ReadFile(calls); len(b2) != len(b) {
		t.Errorf("the refused cold step called the driver: %s", b2[len(b):])
	}
}

// Red (the smoke's cold point was not cold): the capped filer's restart
// re-reads the store, so the eviction must come AFTER the restart (and the
// filer answering), right before the cold measure. Stand-ins: the driver
// keeps a residency state (evict drops it to 0; a --check-cold measure types
// the point from it), the spawn of the restarted filer brings the store back
// into the cache (0.8), the recorded filer is a fake /proc entry that a
// stand-in kill retires. Evict-then-restart types the point cold_not_cold;
// restart-then-evict types it cold.
func TestM1ColdEvictsAfterTheCappedRestart(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	work := t.TempDir()
	proc := filepath.Join(work, "proc")
	for _, d := range []string{"bin", "m1", filepath.Join("proc", "4242")} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := filepath.ToSlash(work)
	write := func(name, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("state", "1.0\n", 0o644)
	write(filepath.Join("proc", "4242", "stat"), "4242 (weed) S"+strings.Repeat(" 0", 18)+" 99 0 0\n", 0o644)
	write("owned", "4242 99 weed-filer\n", 0o644)
	write(filepath.Join("bin", "m1-filer"), `#!/bin/sh
echo "$*" >> '`+w+`/calls'
case " $* " in *" --phase evict "*) echo 0 > '`+w+`/state' ;; esac
case " $* " in *" --check-cold "*) if [ "$(cat '`+w+`/state')" = 0 ]; then echo cold; else echo cold_not_cold; fi > '`+w+`/typed' ;; esac
`, 0o755)
	write("own.sh", `#!/bin/sh
echo "own $*" >> '`+w+`/calls'
[ "$1" = spawn ] && echo 0.8 > '`+w+`/state'
exit 0
`, 0o755)
	write("kill.sh", `#!/bin/sh
mv "$PROC/$2" "$PROC/gone-$2"
`, 0o755)
	script, _ := filepath.Abs(filepath.Join("..", "..", "scenarios", "m1", "m1-filer.sh"))
	cmd := exec.Command(bash, filepath.ToSlash(script), "cold", w, "tok", w+"/own.sh")
	cmd.Env = append(os.Environ(), "LADDER=100 300", "SEED=s", "PER_VOLUME=100", "CONCS=1", "LOOKUPS=5", "UPDATES_PER_VOLUME=2",
		"STALE_EVERY=1000", "LIST_PAGES=1", "LIST_FULL=1", "RAND_SEED=1", "WEED=/bin/weed", "FILER_GRPC=127.0.0.1:1",
		"FILER_METRICS=127.0.0.1:2", "VOLUME_HTTP=127.0.0.1:3", "COLD_MEMORY_MAX=2G", "COLD_EVICT=true", "MP=1", "FP=2", "FG=3", "FM=4",
		"PROC="+filepath.ToSlash(proc), "KILL="+w+"/kill.sh", "SYSTEMD_RUN=true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cold: %v %s", err, out)
	}
	typed, _ := os.ReadFile(filepath.Join(work, "typed"))
	calls, _ := os.ReadFile(filepath.Join(work, "calls"))
	if strings.TrimSpace(string(typed)) != "cold" {
		t.Fatalf("the cold point typed %q; the steps:\n%s", typed, calls)
	}
	var order []string
	for _, l := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		f := strings.Fields(l)
		switch {
		case f[0] == "own":
			order = append(order, "spawn "+f[4])
		case len(f) > 1 && f[0] == "--phase":
			order = append(order, f[1]+" "+f[3])
		}
	}
	if want := "spawn weed-filer-cold,probe cold,evict cold,measure cold"; strings.Join(order, ",") != want {
		t.Errorf("cold steps %v, want %s", order, want)
	}
}
