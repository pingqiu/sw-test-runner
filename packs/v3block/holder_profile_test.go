package v3block

// The holder's Go memory limit and CPU profile directory (blockvolume
// --memory-limit-mib, --cpu-profile-dir) as attach params, and the typed CPU
// profile toggle (v3_op_cpu_profile). Red controls: a flag on the command
// line without its param, a flag missing with it, a 0 dropped, and a
// SIGUSR1 sent to a holder that has no profile directory.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// launchOf is the holder's launch command among a run's commands.
func launchOf(calls []string) string {
	for _, c := range calls {
		if strings.Contains(c, "setsid") && strings.Contains(c, "/blockvolume") {
			return c
		}
	}
	return ""
}

func attachInvoke(r eqRun) map[string]any {
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke && rec.Verb == "attach" {
			return rec.Args
		}
	}
	return nil
}

func TestAttachHolderMemoryLimitAndProfileDir(t *testing.T) {
	for _, tc := range []struct {
		name         string
		params, vars map[string]string
		flags        []string // on the command line, in this order
		mem          any      // the invoke's holder_memory_limit_mib (nil: absent)
		dir          any      // the invoke's holder_cpu_profile_dir (nil: absent)
	}{
		{name: "absent: today's command line", mem: nil, dir: nil},
		{name: "a limit as a param", params: map[string]string{"holder_memory_limit_mib": "2048"}, flags: []string{"--memory-limit-mib 2048"}, mem: float64(2048)},
		{name: "0 is passed, never dropped", params: map[string]string{"holder_memory_limit_mib": "0"}, flags: []string{"--memory-limit-mib 0"}, mem: float64(0)},
		{name: "both from the run's vars", vars: map[string]string{"holder_memory_limit_mib": "2048", "holder_cpu_profile_dir": "/w/log/cpu-profile"},
			flags: []string{"--memory-limit-mib 2048", "--cpu-profile-dir /w/log/cpu-profile"}, mem: float64(2048), dir: "/w/log/cpu-profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := map[string]string{"volume": "v1"}
			for k, v := range tc.params {
				p[k] = v
			}
			vars := map[string]string{"guest_connect_variant": "csi_plain"}
			for k, v := range tc.vars {
				vars[k] = v
			}
			r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: tc.name, params: p, vars: vars, rules: attachRules(nil)}, false)
			if r.err != nil {
				t.Fatal(r.err)
			}
			launch := launchOf(r.calls)
			if launch == "" {
				t.Fatalf("no launch among %q", r.calls)
			}
			for _, f := range []string{"--memory-limit-mib", "--cpu-profile-dir"} {
				want := false
				for _, w := range tc.flags {
					want = want || strings.HasPrefix(w, f+" ")
				}
				if got := strings.Contains(launch, f); got != want {
					t.Errorf("%s on the command line: %v, want %v: %s", f, got, want, launch)
				}
			}
			for _, w := range tc.flags {
				if !strings.Contains(launch, " "+w+" ") {
					t.Errorf("command line lacks %q: %s", w, launch)
				}
			}
			args := attachInvoke(r)
			if args == nil {
				t.Fatal("no attach invoke")
			}
			if got := args["holder_memory_limit_mib"]; got != tc.mem {
				t.Errorf("invoke records holder_memory_limit_mib %#v, want %#v", got, tc.mem)
			}
			if got := args["holder_cpu_profile_dir"]; got != tc.dir {
				t.Errorf("invoke records holder_cpu_profile_dir %#v, want %#v", got, tc.dir)
			}
			// The profile directory exists before the holder starts (it
			// refuses one that does not, cmd/blockvolume/cpuprofile.go).
			mk := ""
			for _, c := range r.calls {
				if strings.HasPrefix(c, "mkdir -p") {
					mk = c
				}
			}
			if d, _ := tc.dir.(string); d != "" && !strings.Contains(mk, " "+d) || d == "" && strings.Contains(mk, "cpu-profile") {
				t.Errorf("mkdir %q for profile dir %q", mk, d)
			}
		})
	}
	// Not a number, or not an absolute path: the runner's error, nothing recorded.
	for k, v := range map[string]string{"holder_memory_limit_mib": "2g", "holder_cpu_profile_dir": "rel/dir"} {
		r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: k, params: map[string]string{"volume": "v1", k: v}, vars: map[string]string{"guest_connect_variant": "csi_plain"}, rules: attachRules(nil)}, false)
		if r.err == nil || len(invokes(r.records)) != 0 {
			t.Errorf("%s=%q: err %v, records %v", k, v, r.err, r.records)
		}
	}
}

// A holder the runner stopped is started again with the command line it ran
// with (read from /proc before the stop): its limit and profile directory
// stay.
func TestRestartedHolderKeepsItsLimitAndProfileDir(t *testing.T) {
	argv := append(append([]string{}, holderArgv...), "--memory-limit-mib", "2048", "--cpu-profile-dir", "/w/log/cpu-profile")
	vols := faultVols(true)
	b, _ := json.Marshal(argv)
	vols[0].Extra["argv"] = string(b)
	rules := []eqRule{
		{"/proc/4242", []eqAnswer{{out: "absent\n"}}},
		{"ss -Hltnp", []eqAnswer{{}, {out: ownListeners}}},
		{"mkdir -p", []eqAnswer{{}}},
		{"setsid", []eqAnswer{{out: "5555\n"}}},
		{"/proc/5555", []eqAnswer{{out: "start 200\n"}}},
		{"/status?volume=v1", []eqAnswer{statusOf("v1", 3, true)}},
		{"subsysnqn", []eqAnswer{{out: scanOne}}},
	}
	r := runEq(t, blockActions.Handler("v3_op_restart_holder"), eqCase{name: "restart", params: map[string]string{"process": "blockvolume:0", "ready_seconds": "2"},
		vars: faultVars(t, map[string]string{"guest_connect_variant": "csi_plain"}), vols: vols, rules: rules}, false)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if l := launchOf(r.calls); !strings.Contains(l, " --memory-limit-mib 2048 --cpu-profile-dir /w/log/cpu-profile") {
		t.Errorf("relaunch: %s", l)
	}
}

// profNode is a scripted holder host for the CPU profile toggle: the
// directory's listing, the signal and the profile's integrity check.
type profNode struct {
	files   map[string]int64 // name -> size in the profile directory
	signal  string           // the signal command's answer ("" sends)
	onSig   func(*profNode)  // what the holder does on SIGUSR1
	intact  bool             // gzip -t of the profile passes
	lost    bool             // the signal is delivered but its answer is lost
	calls   []string
	signals int
}

func (n *profNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.calls = append(n.calls, cmd)
	switch {
	case strings.Contains(cmd, "kill -USR1"):
		if n.signal != "" {
			return n.signal, "", 0, nil
		}
		n.signals++
		if n.onSig != nil {
			n.onSig(n)
		}
		if n.lost {
			return "", "", -1, errors.New("ssh: connection reset")
		}
		return "sent " + cmdline(holderArgv) + "\n", "", 0, nil
	case strings.Contains(cmd, "gzip -t"):
		for name, size := range n.files {
			if strings.Contains(cmd, name) && n.intact {
				return fmt.Sprintf("%d\n", size), "", 0, nil
			}
		}
		return "", "gzip: unexpected end of file", 1, nil
	case profListing.MatchString(cmd):
		pid := profListing.FindStringSubmatch(cmd)[1]
		var b strings.Builder
		for name, size := range n.files {
			if strings.HasPrefix(name, "blockvolume-"+pid+"-") {
				fmt.Fprintf(&b, "%s %d\n", name, size)
			}
		}
		return b.String(), "", 0, nil
	}
	return "", "no rule", 127, nil
}

func (n *profNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, "ROOT "+cmd)
}

// profRun runs the steps on one context (the volume's state carries over)
// and answers each step's return and the history's records.
var profListing = regexp.MustCompile(`/blockvolume-([0-9]+)-\*\.pprof`)

func profRun(t *testing.T, node *profNode, argv []string, steps ...map[string]string) ([]map[string]string, []error, []tr.HistoryRecord) {
	t.Helper()
	return profRunHook(t, node, argv, nil, steps...)
}

// profRunHook is profRun with between(i) run before step i (a delayed file,
// a holder restarted).
func profRunHook(t *testing.T, node *profNode, argv []string, between func(int, *profNode, *tr.ActionContext), steps ...map[string]string) ([]map[string]string, []error, []tr.HistoryRecord) {
	t.Helper()
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	defer func() { opNode = old }()
	actx := &tr.ActionContext{Vars: eqBaseVars(), Log: func(string, ...interface{}) {}}
	vs := eqVolumes()
	vs[0].PID, vs[0].PIDStart = "4242", "100"
	b, _ := json.Marshal(argv)
	vs[0].Extra = map[string]string{"launch_argv": string(b)}
	for _, v := range vs {
		saveVolume(actx, v)
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	hist, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx.History = hist
	var rets []map[string]string
	var errs []error
	for i, s := range steps {
		if between != nil {
			between(i, node, actx)
		}
		params := map[string]string{"volume": "v1"}
		for k, v := range s {
			params[k] = v
		}
		ret, err := v3OpCpuProfile(context.Background(), actx, tr.Action{Action: "v3_op_cpu_profile", Params: params})
		rets, errs = append(rets, ret), append(errs, err)
	}
	if err := hist.Close(); err != nil {
		t.Fatal(err)
	}
	return rets, errs, records(t, p)
}

func invokes(recs []tr.HistoryRecord) []tr.HistoryRecord {
	var out []tr.HistoryRecord
	for _, r := range recs {
		if r.Kind == tr.HistoryInvoke {
			out = append(out, r)
		}
	}
	return out
}

func completes(recs []tr.HistoryRecord) []tr.HistoryRecord {
	var out []tr.HistoryRecord
	for _, r := range recs {
		if r.Kind == tr.HistoryComplete {
			out = append(out, r)
		}
	}
	return out
}

var profArgv = append(append([]string{}, holderArgv...), "--cpu-profile-dir", "/w/log/cpu-profile")

func TestCPUProfileStartThenStop(t *testing.T) {
	node := &profNode{files: map[string]int64{"blockvolume-4242-9.pprof": 77}, intact: true}
	node.onSig = func(n *profNode) {
		if n.signals == 1 {
			n.files["blockvolume-4242-10.pprof"] = 0 // started: the file is created, empty
		} else {
			n.files["blockvolume-4242-10.pprof"] = 4321 // stopped: written out
		}
	}
	rets, errs, recs := profRun(t, node, profArgv, map[string]string{"phase": "start"}, map[string]string{"phase": "stop"})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if rets[0]["value"] != tr.OutcomeOK || rets[1]["value"] != tr.OutcomeOK || node.signals != 2 {
		t.Fatalf("start %v, stop %v, %d signals", rets[0], rets[1], node.signals)
	}
	cs := completes(recs)
	if len(cs) != 2 {
		t.Fatalf("records %v", recs)
	}
	inv := recs[0]
	if inv.Verb != "cpu_profile" || inv.Op != "Env.CpuProfile" || inv.Volume != "v1" || inv.Args["phase"] != "start" || inv.Args["dir"] != "/w/log/cpu-profile" {
		t.Errorf("invoke %+v", inv)
	}
	const path = "/w/log/cpu-profile/blockvolume-4242-10.pprof"
	if cs[0].Result["path"] != path || cs[1].Result["path"] != path || cs[1].Result["size_bytes"] != float64(4321) {
		t.Errorf("start %v, stop %v", cs[0].Result, cs[1].Result)
	}
	// Only the holder's recorded pid, checked against its start time.
	for _, c := range node.calls {
		if strings.Contains(c, "kill -USR1") && (!strings.Contains(c, "kill -USR1 4242") || !strings.Contains(c, "/proc/4242/stat") || strings.Contains(c, "pkill") || strings.Contains(c, "pgrep")) {
			t.Errorf("signal: %s", c)
		}
	}
}

// Red: a holder started without a profile directory ends on SIGUSR1 (Go's
// default for an unhandled SIGUSR1), so nothing is sent: refused.
func TestCPUProfileRefusedWithoutADir(t *testing.T) {
	for _, phase := range []string{"start", "stop"} {
		node := &profNode{files: map[string]int64{}}
		rets, errs, recs := profRun(t, node, holderArgv, map[string]string{"phase": phase})
		if errs[0] != nil {
			t.Fatal(errs[0])
		}
		cs := completes(recs)
		if rets[0]["value"] != tr.OutcomeRefused || len(cs) != 1 || cs[0].Outcome != tr.OutcomeRefused || node.signals != 0 {
			t.Errorf("%s: %v, records %v, %d signals", phase, rets[0], recs, node.signals)
		}
		if d, _ := cs[0].Result["detail"].(string); !strings.Contains(d, "--cpu-profile-dir") {
			t.Errorf("%s: detail %q", phase, d)
		}
	}
}

func TestCPUProfileOutcomes(t *testing.T) {
	type step = map[string]string
	newFile := func(n *profNode) { n.files["blockvolume-4242-1.pprof"] = 0 }
	for _, tc := range []struct {
		name    string
		node    *profNode
		steps   []step
		want    []string
		signals int
	}{
		{"stop with no profile started: nothing sent", &profNode{files: map[string]int64{}}, []step{{"phase": "stop"}}, []string{"refused"}, 0},
		{"start twice: the second would stop it, nothing sent", &profNode{files: map[string]int64{}, onSig: newFile}, []step{{"phase": "start"}, {"phase": "start"}}, []string{"ok", "refused"}, 1},
		{"the holder is gone: nothing sent", &profNode{files: map[string]int64{}, signal: "gone\n"}, []step{{"phase": "start"}}, []string{"refused"}, 0},
		{"no new file after the signal", &profNode{files: map[string]int64{}}, []step{{"phase": "start", "wait_seconds": "0"}}, []string{"unknown"}, 1},
		{"the profile never completes", &profNode{files: map[string]int64{}, onSig: newFile}, []step{{"phase": "start"}, {"phase": "stop", "wait_seconds": "0"}}, []string{"ok", "unknown"}, 2},
		{"after an unknown stop nothing runs", &profNode{files: map[string]int64{}, onSig: newFile}, []step{{"phase": "start"}, {"phase": "stop", "wait_seconds": "0"}, {"phase": "stop"}}, []string{"ok", "unknown", "refused"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rets, errs, _ := profRun(t, tc.node, profArgv, tc.steps...)
			var got []string
			for i, r := range rets {
				if errs[i] != nil {
					t.Fatalf("step %d: %v", i, errs[i])
				}
				got = append(got, r["value"])
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") || tc.node.signals != tc.signals {
				t.Errorf("outcomes %v (want %v), %d signals (want %d)", got, tc.want, tc.node.signals, tc.signals)
			}
		})
	}
	// A phase it does not know: the runner's error, nothing recorded.
	_, errs, recs := profRun(t, &profNode{files: map[string]int64{}}, profArgv, map[string]string{"phase": "toggle"})
	if errs[0] == nil || len(invokes(recs)) != 0 {
		t.Errorf("phase toggle: err %v, records %v", errs[0], recs)
	}
}

// The holder toggles, so a signal that may have been delivered is never
// followed by a blind second one: its state stays starting or stopping,
// bound to the holder's identity, until the directory settles it, and every
// start or stop meanwhile is refused with nothing sent. Red controls: a
// delayed file, a lost answer, an unknown stop; a restarted holder makes
// the record stale.
func TestCPUProfileNoBlindToggle(t *testing.T) {
	type step = map[string]string
	start0, stop, stop0, start := step{"phase": "start", "wait_seconds": "0"}, step{"phase": "stop"}, step{"phase": "stop", "wait_seconds": "0"}, step{"phase": "start"}
	addFile := func(at int, name string) func(int, *profNode, *tr.ActionContext) {
		return func(i int, n *profNode, _ *tr.ActionContext) {
			if i == at {
				n.files[name] = 100
			}
		}
	}
	for _, tc := range []struct {
		name    string
		node    *profNode
		between func(int, *profNode, *tr.ActionContext)
		steps   []step
		want    []string
		signals int
	}{
		// A start whose file appears late: the stop after it sends nothing
		// while no file is seen, and a start sends nothing either.
		{"delayed file, not yet seen", &profNode{files: map[string]int64{}}, nil,
			[]step{start0, stop, start}, []string{"unknown", "refused", "refused"}, 1},
		// Once the file is seen, the start is settled as running: a start is
		// refused (it would stop it), a stop is sent and completes.
		{"delayed file, then seen", &profNode{files: map[string]int64{}, intact: true}, addFile(1, "blockvolume-4242-1.pprof"),
			[]step{start0, start, stop}, []string{"unknown", "refused", "ok"}, 2},
		// The signal was delivered (the file appears) but its answer was lost.
		{"lost answer, file seen", &profNode{files: map[string]int64{}, lost: true, intact: true, onSig: func(n *profNode) { n.files["blockvolume-4242-1.pprof"] = 100 }}, nil,
			[]step{start, start}, []string{"unknown", "refused"}, 1},
		{"lost answer, no file", &profNode{files: map[string]int64{}, lost: true}, nil,
			[]step{start, stop, start}, []string{"unknown", "refused", "refused"}, 1},
		// A stop whose profile is not complete: no start, no stop is sent
		// until it is; once complete, a start is sent again.
		{"unknown stop, not complete", &profNode{files: map[string]int64{}, onSig: func(n *profNode) { n.files["blockvolume-4242-1.pprof"] = 100 }}, nil,
			[]step{start, stop0, start, stop}, []string{"ok", "unknown", "refused", "refused"}, 2},
		{"unknown stop, then complete", &profNode{files: map[string]int64{}, onSig: func(n *profNode) {
			if n.signals == 3 {
				n.files["blockvolume-4242-2.pprof"] = 100
			} else {
				n.files["blockvolume-4242-1.pprof"] = 100
			}
		}}, func(i int, n *profNode, _ *tr.ActionContext) { n.intact = i >= 2 },
			[]step{start, stop0, start}, []string{"ok", "unknown", "ok"}, 3},
		// The holder restarted: the starting record names another process,
		// which is gone; it is ignored and the new holder's start is sent.
		{"a restarted holder", &profNode{files: map[string]int64{}, onSig: func(n *profNode) {
			if n.signals == 2 {
				n.files["blockvolume-5151-1.pprof"] = 100
			}
		}}, func(i int, _ *profNode, actx *tr.ActionContext) {
			if i == 1 {
				v, _ := loadVolume(actx, "v1")
				v.PID, v.PIDStart = "5151", "900"
				saveVolume(actx, v)
			}
		}, []step{start0, start}, []string{"unknown", "ok"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rets, errs, recs := profRunHook(t, tc.node, profArgv, tc.between, tc.steps...)
			var got []string
			for i, r := range rets {
				if errs[i] != nil {
					t.Fatalf("step %d: %v", i, errs[i])
				}
				got = append(got, r["value"])
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") || tc.node.signals != tc.signals {
				t.Errorf("outcomes %v (want %v), %d signals (want %d)", got, tc.want, tc.node.signals, tc.signals)
				for _, c := range completes(recs) {
					t.Logf("  %s %v", c.Outcome, c.Result)
				}
			}
		})
	}
}
