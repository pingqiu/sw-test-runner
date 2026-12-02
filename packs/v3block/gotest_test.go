package v3block

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

func f64(v float64) *float64 { return &v }

func ev(action, test, output string, elapsed *float64) goTestEvent {
	return goTestEvent{Action: action, Test: test, Output: output, Elapsed: elapsed}
}

// The outcome of one run comes from the test's own terminal event, its exit
// status and its wall time; a run with no event is never a pass.
func TestGoTestRunClassification(t *testing.T) {
	const name = "TestX"
	T := 10 * time.Second
	run := []goTestEvent{ev("run", name, "", nil), ev("output", name, "=== RUN   TestX\n", nil)}
	with := func(extra ...goTestEvent) []goTestEvent { return append(append([]goTestEvent(nil), run...), extra...) }
	failing := with(ev("output", name, "    x_test.go:4: before\n", nil), ev("output", name, "    x_test.go:9: boom\n", nil),
		ev("output", name, "        second line\n", nil), ev("output", name, "--- FAIL: TestX (1.50s)\n", nil), ev("fail", name, "", f64(1.5)))
	for _, c := range []struct {
		what    string
		evs     []goTestEvent
		exit    int
		wall    time.Duration
		outcome string
		errLine string
	}{
		{"pass", with(ev("pass", name, "", f64(2.25))), 0, 3 * time.Second, goTestPass, ""},
		{"a pass event, then exit 1", with(ev("pass", name, "", f64(2))), 1, 3 * time.Second, goTestUnknown, ""},
		{"fail", failing, 1, 2 * time.Second, goTestFail, "x_test.go:4: before"},
		{"skip", with(ev("skip", name, "", f64(0))), 0, time.Second, goTestSkip, ""},
		{"killed by the outer timeout", with(ev("output", name, "panic: test timed out after 10s\n", nil)), 124, 70 * time.Second, goTestTimeout, "panic: test timed out after 10s"},
		{"KILL after the grace", run, 137, 100 * time.Second, goTestTimeout, ""},
		{"a pass event, then killed on the way out", with(ev("pass", name, "", f64(1))), 124, 70 * time.Second, goTestTimeout, ""},
		{"the binary's own timeout: no event", with(ev("output", name, "panic: test timed out after 10s\n", nil)), 2, 10*time.Second + 5*time.Millisecond, goTestTimeout, "panic: test timed out after 10s"},
		{"a panic: no event", with(ev("output", name, "--- FAIL: TestX (0.00s)\n", nil), ev("output", name, "panic: pp [recovered]\n", nil)), 2, time.Second, goTestUnknown, "panic: pp [recovered]"},
		{"os.Exit(0) mid-test: no event", run, 0, time.Second, goTestUnknown, ""},
		{"no test matched", []goTestEvent{ev("output", "", "testing: warning: no tests to run\n", nil), ev("pass", "", "", f64(0))}, 0, time.Second, goTestUnknown, ""},
		{"another test's pass", with(ev("pass", "TestXY", "", f64(1))), 0, time.Second, goTestUnknown, ""},
	} {
		r := classifyGoTestRun(c.evs, name, c.exit, c.wall, T)
		if r.Outcome != c.outcome || r.ErrorLine != c.errLine {
			t.Errorf("%s: outcome %q error line %q; want %q %q (reason %q)", c.what, r.Outcome, r.ErrorLine, c.outcome, c.errLine, r.Reason)
		}
		if r.Outcome == goTestPass && (r.ElapsedMs != 2250 || len(r.Tail) != 0) {
			t.Errorf("%s: a pass records elapsed %d ms and no tail %v", c.what, r.ElapsedMs, r.Tail)
		}
		if r.Outcome != goTestPass && len(r.Tail) == 0 && len(c.evs) > 0 {
			t.Errorf("%s: no tail kept", c.what)
		}
	}
	if r := classifyGoTestRun(failing, name, 1, time.Second, T); r.ElapsedMs != 1500 || r.Tail[len(r.Tail)-1] != "--- FAIL: TestX (1.50s)" {
		t.Errorf("a fail: elapsed %d, tail %q", r.ElapsedMs, r.Tail)
	}
	var long []goTestEvent
	for i := 0; i < 50; i++ {
		long = append(long, ev("output", name, fmt.Sprintf("line %d\n", i), nil))
	}
	long = append(long, ev("fail", name, "", f64(1)))
	if r := classifyGoTestRun(long, name, 1, time.Second, T); len(r.Tail) != goTestTailLines || r.Tail[0] != "line 30" {
		t.Errorf("the tail keeps the last %d lines: %q", goTestTailLines, r.Tail)
	}
}

func TestGoTestParams(t *testing.T) {
	ok := map[string]string{"product_src": "/p/", "pkg": "./cmd/blockvolume", "tests": "TestA  TestB", "count": "20", "run_timeout_seconds": "900", "out_dir": "/o"}
	g, err := readGoTestParams(ok)
	if err != nil || g.src != "/p" || len(g.tests) != 2 || g.count != 20 || g.runTimeout != 900*time.Second || g.buildTimeout != goTestBuildDefaultSeconds*time.Second {
		t.Fatalf("%+v %v", g, err)
	}
	for k, v := range map[string]string{"product_src": "", "pkg": "cmd/blockvolume", "tests": "TestA TestA", "count": "0", "run_timeout_seconds": "x", "out_dir": "", "build_timeout_seconds": "-1"} {
		bad := map[string]string{}
		for a, b := range ok {
			bad[a] = b
		}
		bad[k] = v
		if _, err := readGoTestParams(bad); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
	for _, pkg := range []string{"./...", "./a/../b", "./cmd/..."} {
		bad := map[string]string{}
		for a, b := range ok {
			bad[a] = b
		}
		bad["pkg"] = pkg
		if _, err := readGoTestParams(bad); err == nil {
			t.Errorf("pkg %q accepted", pkg)
		}
	}
}

func goTestHistory(t *testing.T, p string) []tr.HistoryRecord {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []tr.HistoryRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for sc.Scan() {
		var r tr.HistoryRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// The step through a fake node: the commands it issues (one process per
// run, the CI's flags), a record per run as it ends and the summary, and a
// failed build recorded with no runs before the step fails.
func TestGoTestStepRecords(t *testing.T) {
	pass := `{"Action":"run","Test":"TestA"}` + "\n" + `{"Action":"pass","Test":"TestA","Elapsed":1.5}` + "\n"
	fail := `{"Action":"run","Test":"TestB"}` + "\n" + `{"Action":"output","Test":"TestB","Output":"    b_test.go:7: no quorum\n"}` + "\n" + `{"Action":"fail","Test":"TestB","Elapsed":2}` + "\n"
	n := (&fakeNode{}).on("rev-parse HEAD", ok("abc123\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
		on("go list", ok("example.com/p/cmd/blockvolume\n")).on("mkdir -p /o/bin", ok("")).on("go test -c", ok("")).
		on("-test.run '^TestA$'", ok("0\n")).on("-test.run '^TestB$'", ok("1\n"), ok("0\n")).
		on("TestA-0", ok(pass)).on("TestB-01.out", ok(fail)).on("TestB-02.out", ok(strings.Replace(fail, `"fail"`, `"pass"`, 1)))
	actx, p := deadlineCtx(t, n)
	params := map[string]string{"product_src": "/p", "pkg": "./cmd/blockvolume", "tests": "TestA TestB", "count": "2", "run_timeout_seconds": "900",
		"out_dir": "/o", "tags": "subprocess chunkstore_integration", "runner_src": "/r"}
	out, err := v3GoTest(context.Background(), actx, tr.Action{Node: "host", Params: params})
	if err != nil || out["value"] != "/o" {
		t.Fatalf("%v %v (calls %q)", out, err, n.calls)
	}
	actx.History.Close()
	runCmds := 0
	for _, c := range n.calls {
		if strings.Contains(c, "-test.run") {
			runCmds++
			for _, w := range []string{"cd /p/cmd/blockvolume &&", "timeout -k 30 960 /o/bin/blockvolume.test", "-test.v=test2json -test.count=1 -test.timeout 900s", "SWBLOCK_TEST_LOG_DIR=/o/logs/", ">/o/runs/"} {
				if !strings.Contains(c, w) {
					t.Errorf("run command %q lacks %q", c, w)
				}
			}
		}
		if strings.Contains(c, "go test -c") && !strings.Contains(c, "-tags 'subprocess chunkstore_integration' -o /o/bin/blockvolume.test ./cmd/blockvolume") {
			t.Errorf("build command %q", c)
		}
		if strings.Contains(c, "go tool test2json") && !strings.Contains(c, "-p example.com/p/cmd/blockvolume") {
			t.Errorf("conversion %q", c)
		}
	}
	if runCmds != 4 {
		t.Errorf("%d run processes, want 4 (2 tests x 2)", runCmds)
	}
	recs := goTestHistory(t, p)
	var verbs []string
	for _, r := range recs {
		verbs = append(verbs, r.Kind+":"+r.Verb)
	}
	want := "observe:go_test_run observe:go_test_run observe:go_test_run observe:go_test_run observe:go_test end:"
	if strings.Join(verbs, " ") != want {
		t.Fatalf("records %q, want %q", strings.Join(verbs, " "), want)
	}
	s := recs[4].Result
	if s["product_sha"] != "abc123" || s["go_version"] != "go1.25.6" || s["runner_sha"] != "abc123" || s["count"] != float64(2) || s["product_dirty"] != false {
		t.Errorf("summary %v", s)
	}
	tests := s["tests"].([]any)
	b := tests[1].(map[string]any)
	if b["test"] != "TestB" || b["runs"] != float64(2) || b["fail"] != float64(1) || b["pass"] != float64(1) {
		t.Errorf("TestB %v", b)
	}
	first := b["per_run"].([]any)[0].(map[string]any)
	if first["outcome"] != "fail" || first["error_line"] != "b_test.go:7: no quorum" || first["exit"] != float64(1) || first["elapsed_ms"] != float64(2000) {
		t.Errorf("TestB run 1 %v", first)
	}

	// A failed build: the summary with build_error and no runs, then the step fails.
	nb := (&fakeNode{}).on("rev-parse HEAD", ok("abc\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
		on("go list", ok("example.com/p\n")).on("mkdir -p", ok("")).on("go test -c", fakeAnswer{errOut: "x.go:1: syntax error\n", code: 1})
	actx, p = deadlineCtx(t, nb)
	if _, err := v3GoTest(context.Background(), actx, tr.Action{Node: "host", Params: params}); err == nil || !strings.Contains(err.Error(), "did not build") {
		t.Fatalf("a failed build: %v", err)
	}
	actx.History.Close()
	recs = goTestHistory(t, p)
	if len(recs) != 2 || recs[0].Verb != "go_test" || !strings.Contains(fmt.Sprint(recs[0].Result["build_error"]), "syntax error") {
		t.Fatalf("a failed build's records: %+v", recs)
	}
	for _, x := range recs[0].Result["tests"].([]any) {
		if x.(map[string]any)["runs"] != float64(0) {
			t.Errorf("a failed build records a run: %v", x)
		}
	}
}

// bashNode runs commands as the local node does (bash -c).
type bashNode struct{}

func (bashNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	var o, e strings.Builder
	c.Stdout, c.Stderr = &o, &e
	err := c.Run()
	if x, isExit := err.(*exec.ExitError); isExit {
		return o.String(), e.String(), x.ExitCode(), nil
	}
	if err != nil {
		return o.String(), e.String(), -1, err
	}
	return o.String(), e.String(), 0, nil
}

func (b bashNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return b.Run(ctx, cmd)
}

// The step for real against a small generated module: a pass, a fail, the
// test binary's own timeout, an os.Exit with no event and a skip, each its
// own process, each read from go tool test2json's events. Needs bash, git,
// go and timeout on PATH (not the Windows bash launcher).
func TestGoTestStepRunsRealProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a test binary")
	}
	for _, tool := range []string{"bash", "git", "go", "timeout"} {
		p, err := exec.LookPath(tool)
		if err != nil || (runtime.GOOS == "windows" && strings.Contains(strings.ToLower(p), `\windows\system32`)) {
			t.Skipf("%s not on PATH (or the Windows launcher): %v", tool, err)
		}
	}
	dir := filepath.ToSlash(t.TempDir())
	src := dir + "/src"
	files := map[string]string{
		"go.mod": "module example.com/gt\n\ngo 1.22\n",
		"p/p.go": "package p\n",
		"p/p_test.go": `//go:build gtcase

package p

import (
	"os"
	"testing"
	"time"
)

func TestOK(t *testing.T)   { t.Log("fine") }
func TestBad(t *testing.T)  { t.Fatalf("no quorum: 1 fenced survivors, need 2") }
func TestHang(t *testing.T) { time.Sleep(time.Hour) }
func TestExit(t *testing.T) { os.Exit(0) }
func TestSkip(t *testing.T) { t.Skip("Linux only") }
`,
	}
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"git init -q", "git -c user.email=t@example.com -c user.name=t add -A", "git -c user.email=t@example.com -c user.name=t commit -qm x"} {
		if out, err := exec.Command("bash", "-c", "cd '"+src+"' && "+c).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", c, err, out)
		}
	}
	actx, p := deadlineCtx(t, bashNode{})
	params := map[string]string{"product_src": src, "pkg": "./p", "tests": "TestOK TestBad TestHang TestExit TestSkip", "count": "2",
		"run_timeout_seconds": "3", "out_dir": dir + "/out", "tags": "gtcase"}
	if _, err := v3GoTest(context.Background(), actx, tr.Action{Node: "host", Params: params}); err != nil {
		t.Fatal(err)
	}
	actx.History.Close()
	// V3_GO_TEST_KEEP=<file> keeps the history, for the checker and the
	// report to be run on a real one.
	if keep := os.Getenv("V3_GO_TEST_KEEP"); keep != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keep, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recs := goTestHistory(t, p)
	s := recs[len(recs)-2]
	if s.Verb != "go_test" || s.Result["import_path"] != "example.com/gt/p" || len(fmt.Sprint(s.Result["product_sha"])) != 40 {
		t.Fatalf("summary %v", s.Result)
	}
	want := map[string]string{"TestOK": "pass", "TestBad": "fail", "TestHang": "timeout", "TestExit": "unknown", "TestSkip": "skip"}
	for _, x := range s.Result["tests"].([]any) {
		m := x.(map[string]any)
		name := m["test"].(string)
		runs := m["per_run"].([]any)
		if len(runs) != 2 || m["runs"] != float64(2) {
			t.Errorf("%s: %d runs", name, len(runs))
		}
		for _, r := range runs {
			rr := r.(map[string]any)
			if rr["outcome"] != want[name] {
				t.Errorf("%s run %v: outcome %v, want %s (reason %v, exit %v)", name, rr["n"], rr["outcome"], want[name], rr["reason"], rr["exit"])
			}
			if name == "TestBad" && !strings.Contains(fmt.Sprint(rr["error_line"]), "no quorum: 1 fenced survivors") {
				t.Errorf("TestBad error line %v", rr["error_line"])
			}
			if name == "TestHang" && !strings.HasPrefix(fmt.Sprint(rr["error_line"]), "panic: test timed out after 3s") {
				t.Errorf("TestHang error line %v", rr["error_line"])
			}
		}
	}
}

// cancelOn cancels the step's context when a command matching match runs:
// the step's deadline falling during a run.
type cancelOn struct {
	*fakeNode
	match  string
	cancel context.CancelFunc
}

func (c cancelOn) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, c.match) {
		c.cancel()
	}
	return c.fakeNode.Run(ctx, cmd)
}

// A step whose context ends mid-way: every run it made is recorded as it
// ended, then the summary says interrupted, and the step fails.
func TestGoTestStepInterrupted(t *testing.T) {
	pass := `{"Action":"pass","Test":"TestA","Elapsed":1}` + "\n"
	n := (&fakeNode{}).on("rev-parse HEAD", ok("abc\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
		on("go list", ok("example.com/p\n")).on("mkdir -p /o/bin", ok("")).on("go test -c", ok("")).
		on("-test.run", ok("0\n")).on("go tool test2json", ok(pass))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	node := cancelOn{fakeNode: n, match: "TestA-02.out 2>&1", cancel: cancel}
	actx, p := deadlineCtx(t, node)
	params := map[string]string{"product_src": "/p", "pkg": "./p", "tests": "TestA", "count": "5", "run_timeout_seconds": "60", "out_dir": "/o"}
	_, err := v3GoTest(ctx, actx, tr.Action{Node: "host", Params: params})
	actx.History.Close()
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("an interrupted step: %v", err)
	}
	recs := goTestHistory(t, p)
	var verbs []string
	for _, r := range recs {
		verbs = append(verbs, r.Verb)
	}
	if strings.Join(verbs, " ") != "go_test_run go_test_run go_test " {
		t.Fatalf("records %q", verbs)
	}
	s := recs[2].Result
	a := s["tests"].([]any)[0].(map[string]any)
	if s["interrupted"] == nil || a["runs"] != float64(2) || a["asked"] != float64(5) {
		t.Errorf("summary %v", s)
	}
}
