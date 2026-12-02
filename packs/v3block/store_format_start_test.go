package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// The package's tests start stand-in daemons that answer no -version; the
// exception is test-only, and the tests below turn it off.
func init() { testAllowUnreadableVersion = true }

func noStandIns(t *testing.T) {
	t.Helper()
	saved := testAllowUnreadableVersion
	testAllowUnreadableVersion = false
	t.Cleanup(func() { testAllowUnreadableVersion = saved })
}

type versionFake struct {
	outs []string // one answer per read, the last repeated
	code int
	err  error
	runs int
}

func (f *versionFake) Run(_ context.Context, cmd string) (string, string, int, error) {
	if !strings.HasSuffix(cmd, " -version") {
		return "", "", 1, errors.New("unexpected command " + cmd)
	}
	out := ""
	if len(f.outs) > 0 {
		out = f.outs[min(f.runs, len(f.outs)-1)]
	}
	f.runs++
	return out, "", f.code, f.err
}

func (f *versionFake) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return f.Run(ctx, cmd)
}

const (
	capLine = "blockvolume revision=1 modified=false LAB BUILD(swblock_lab_bigvol)"
	v11Line = "blockvolume revision=1 modified=false LAB BUILD(swblock_lab_bigvol) LAB BUILD(swblock_v11_format)"
	relLine = "blockvolume revision=1 modified=false"
)

// The check: a lab build must say its format, v1.1 needs the format
// marker, v1.0 refuses it, a binary that cannot answer is refused, and the
// version is read on every launch (a binary replaced in place is read again).
func TestStartStoreFormat(t *testing.T) {
	noStandIns(t)
	check := func(f *versionFake, format string) (string, error) {
		return checkStoreFormat(context.Background(), f, "/w/bin/blockvolume", format)
	}
	for name, c := range map[string]struct {
		out, format, want string
	}{
		"v1.1 build, v1.1 asked":        {v11Line, "v1.1", v11Line},
		"format-only build, v1.1 asked": {"x LAB BUILD(swblock_v11_format)", "v1.1", "x LAB BUILD(swblock_v11_format)"},
		"cap build, v1.0 asked":         {capLine, "v1.0", capLine},
		"release build, nothing asked":  {relLine, "", relLine},
	} {
		if got, err := check(&versionFake{outs: []string{c.out + "\n"}}, c.format); err != nil || got != c.want {
			t.Errorf("green, %s: %q %v", name, got, err)
		}
	}
	for name, c := range map[string]struct {
		f      *versionFake
		format string
		diag   string
	}{
		"cap build, nothing asked (the silent v1.0 path)": {&versionFake{outs: []string{capLine}}, "", "is a lab build"},
		"format build, nothing asked":                     {&versionFake{outs: []string{v11Line}}, "", "is a lab build"},
		"v1.1 asked of a cap-only build":                  {&versionFake{outs: []string{capLine}}, "v1.1", "is not built for it"},
		"v1.1 asked of a release build":                   {&versionFake{outs: []string{relLine}}, "v1.1", "is not built for it"},
		"v1.0 asked of a v1.1 build":                      {&versionFake{outs: []string{v11Line}}, "v1.0", "built for the draft v1.1 format"},
		"nothing asked, -version fails":                   {&versionFake{code: 2}, "", "did not answer"},
		"nothing asked, -version empty":                   {&versionFake{outs: []string{"\n"}}, "", "did not answer"},
		"nothing asked, -version cannot run":              {&versionFake{err: errors.New("no such file")}, "", "did not answer"},
		"v1.1 asked, -version fails":                      {&versionFake{code: 2}, "v1.1", "did not answer"},
		"not a format":                                    {&versionFake{outs: []string{relLine}}, "v2", "v1.1, v1.0 or empty"},
	} {
		if _, err := check(c.f, c.format); err == nil || !strings.Contains(err.Error(), c.diag) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.diag)
		}
	}
	// The same node, path and format: first a v1.1 binary, then a cap-only
	// one replaced in place. The second launch reads again and is refused.
	f := &versionFake{outs: []string{v11Line, capLine}}
	if _, err := check(f, "v1.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := check(f, "v1.1"); err == nil || f.runs != 2 {
		t.Errorf("a binary replaced in place at the same path was not read again (%d reads): %v", f.runs, err)
	}
	// A cancelled read is not proof, even where a stand-in may start.
	testAllowUnreadableVersion = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checkStoreFormat(ctx, &versionFake{code: 2}, "/w/bin/blockvolume", ""); err == nil {
		t.Error("a cancelled -version read let the daemon start")
	}
}

func launched(calls []string, what string) bool {
	for _, c := range calls {
		if strings.Contains(c, what) {
			return true
		}
	}
	return false
}

// Every daemon launch path of the pack refuses an undeclared lab build
// before anything launches, driving the real handlers: the kill start, the
// master restart (a swapped binary included), the many-volume attach and the
// declared engine's attach.
func TestEveryLaunchPathChecksTheStoreFormat(t *testing.T) {
	noStandIns(t)
	t.Setenv(storeFormatEnv, "")
	lab := eqRule{"-version", []eqAnswer{{out: "blockmaster revision=1 LAB BUILD(swblock_lab_bigvol)\n"}}}

	// The kill start of the blockmaster.
	ks := killStartCase(t, true, "1", append([]eqRule{lab}, masterRules(seen("ready", "T", "800", "/w/bin/blockmaster", "false", "4", "0"))...))
	done := killStartComplete(t, ks)
	detail, _ := done.Result["detail"].(string)
	if done.Outcome != tr.OutcomeRefused || !strings.Contains(detail, "is a lab build") || launched(ks.calls, "/own.sh spawn") {
		t.Errorf("kill start of an undeclared lab blockmaster: %+v (launched %v)", done, launched(ks.calls, "/own.sh spawn"))
	}

	// The master restart, from its recorded binary and from a swapped one.
	mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
	for name, params := range map[string]map[string]string{
		"restart":         {"process": "blockmaster", "ready_seconds": "2"},
		"swapped restart": {"process": "blockmaster", "ready_seconds": "2", "swap_bin_dir": "/w/new"},
	} {
		rules := []eqRule{lab,
			{"/proc/77", []eqAnswer{{out: "absent\n"}}},
			{"cat /w/owned", []eqAnswer{{out: masterLedger}}},
			{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		}
		c := eqCase{name: name, params: params, vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false), rules: rules}
		r := runEq(t, v3OpRestart, c, false)
		if launched(r.calls, "/own.sh spawn") {
			t.Errorf("%s of an undeclared lab blockmaster launched it: %v", name, r.calls)
		}
		if !launched(r.calls, " -version") {
			t.Errorf("%s did not read the binary's version: %v", name, r.calls)
		}
	}

	// The many-volume attach.
	s := &vsSet{Root: "/w/root", Bin: "/w/bin"}
	v := &vsVolume{Name: "v001", LayoutID: eqLayout, Hosts: vsSpecHosts(30000, 1, "v001")}
	node := &eqNode{rules: []eqRule{{"mkdir -p", []eqAnswer{{}}}, {"-version", []eqAnswer{{out: capLine + "\n"}}}, {"setsid", []eqAnswer{{out: "99\n"}}}}, n: make([]int, 3)}
	o := s.attach(context.Background(), node, v, 0, time.Second)
	if o.Result != "refused" || !strings.Contains(o.Detail, "is a lab build") || launched(node.calls, "setsid") {
		t.Errorf("many-volume attach of an undeclared lab blockvolume: %+v (calls %v)", o, node.calls)
	}

	// The declared engine's attach (through the executor's BeforeStart).
	dc := eqCase{name: "declared", params: map[string]string{"volume": "v1"}, vols: eqVolumes(), rules: []eqRule{
		{"-version", []eqAnswer{{out: capLine + "\n"}}}, {"setsid sh -c", []eqAnswer{{out: "5555\n"}}}, {"ss -Hltnp", []eqAnswer{{}}}, {"mkdir -p", []eqAnswer{{}}},
	}}
	dr := runEq(t, blockActions.Handler("v3_op_attach"), dc, true)
	if launched(dr.calls, "setsid sh -c") {
		t.Errorf("the declared attach launched an undeclared lab blockvolume: %v", dr.calls)
	}
	if !launched(dr.calls, "/blockvolume -version") {
		t.Errorf("the declared attach did not read the binary's version: %v", dr.calls)
	}
}

// The executor re-checks its step's context after the store-format check:
// a step whose deadline passes during the check launches nothing, though the
// launch itself runs in a context of its own.
func TestDeclaredStartPastItsDeadlineDuringTheCheckLaunchesNothing(t *testing.T) {
	defer func(d time.Duration) { exceptionDeadlineOverride = d }(exceptionDeadlineOverride)
	exceptionDeadlineOverride = 200 * time.Millisecond
	saved := blockActions.BeforeStart
	t.Cleanup(func() { blockActions.BeforeStart = saved })
	blockActions.BeforeStart = func(ctx context.Context, _ *tr.ActionContext, _ declared.Runner, _ []string) (map[string]string, error) {
		<-ctx.Done() // a check that outlives the step, then answers success
		return nil, nil
	}
	dc := eqCase{name: "late", params: map[string]string{"volume": "v1"}, vols: eqVolumes(), rules: []eqRule{
		{"setsid sh -c", []eqAnswer{{out: "5555\n"}}}, {"ss -Hltnp", []eqAnswer{{}}}, {"mkdir -p", []eqAnswer{{}}},
	}}
	dr := runEq(t, blockActions.Handler("v3_op_attach"), dc, true)
	if launched(dr.calls, "setsid sh -c") {
		t.Errorf("a step past its deadline during the check launched: %v", dr.calls)
	}
}

// Each kill-start attempt reads the binary's version before its own launch:
// the binary is replaced in place between attempts (v1.1, then cap-only), so
// the second attempt is refused before it spawns, and the first attempt's
// record carries the format and version it was checked against.
func TestEveryKillStartAttemptChecksItsOwnLaunch(t *testing.T) {
	noStandIns(t)
	t.Setenv(storeFormatEnv, "v1.1")
	v11 := "blockmaster revision=1 LAB BUILD(swblock_lab_bigvol) LAB BUILD(swblock_v11_format)"
	swap := eqRule{"-version", []eqAnswer{{out: v11 + "\n"}, {out: "blockmaster revision=1 LAB BUILD(swblock_lab_bigvol)\n"}}}
	// Attempt 1 is not credited (it held its port), so a second runs.
	ks := killStartCase(t, true, "2", append([]eqRule{swap}, masterRules(seen("ready", "T", "800", "/w/bin/blockmaster", "true", "4", "0"))...))
	done := killStartComplete(t, ks)
	spawns := 0
	for _, c := range ks.calls {
		if strings.Contains(c, "/own.sh spawn") {
			spawns++
		}
	}
	detail, _ := done.Result["detail"].(string)
	if done.Outcome != tr.OutcomeUnknown || !strings.Contains(detail, "attempt 2") || !strings.Contains(detail, "is not built for it") || spawns != 1 {
		t.Fatalf("a binary replaced before attempt 2: outcome %s, detail %q, %d spawns (want unknown, attempt 2 refused, one spawn)", done.Outcome, detail, spawns)
	}
	tried, _ := json.Marshal(done.Result["attempts"])
	var attempts []map[string]any
	if err := json.Unmarshal(tried, &attempts); err != nil || len(attempts) != 1 || attempts[0]["store_format"] != "v1.1" || attempts[0]["version"] != v11 {
		t.Fatalf("attempt 1's record does not carry its checked format and version: %s %v", tried, err)
	}
}

// A many-volume launch records, per volume, the format and version line it
// was checked against, in the action's result, also when a step after the
// launch fails; a release run records nothing.
func TestManyVolumeAttachRecordsEachLaunchsStoreFormat(t *testing.T) {
	noStandIns(t)
	t.Setenv(storeFormatEnv, "v1.1")
	s := &vsSet{Root: "/w/root", Bin: "/w/bin"}
	attach := func(name, version string) outcome {
		v := &vsVolume{Name: name, LayoutID: eqLayout, Hosts: vsSpecHosts(30000, 1, name)}
		// The launch itself fails after the check: the evidence stays.
		node := &eqNode{rules: []eqRule{{"mkdir -p", []eqAnswer{{}}}, {"-version", []eqAnswer{{out: version + "\n"}}}, {"setsid", []eqAnswer{{code: 1, errOut: "no exec"}}}}, n: make([]int, 3)}
		o := s.attach(context.Background(), node, v, 0, time.Second)
		o.Volume = name
		return o
	}
	outs := []outcome{attach("v002", v11Line), attach("v001", v11Line)}
	var logs []string
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(f string, a ...interface{}) { logs = append(logs, f) }}
	res, err := report(actx, tr.Action{}, "v3_vs_attach", outs)
	if err == nil {
		t.Fatal("failed launches reported ok")
	}
	want := `{"v1.1 | ` + v11Line + `":["v001","v002"]}`
	if res["store_format_launches"] != want {
		t.Fatalf("store_format_launches = %q, want %q", res["store_format_launches"], want)
	}
	t.Setenv(storeFormatEnv, "")
	if res, _ := report(actx, tr.Action{}, "v3_vs_attach", []outcome{attach("v003", relLine)}); res["store_format_launches"] != "" {
		t.Fatalf("a release run recorded %q", res["store_format_launches"])
	}
}
