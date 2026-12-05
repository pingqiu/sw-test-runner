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
	if err != nil || g.src != "/p" || len(g.tests) != 2 || g.count != 20 || g.runTimeout != 900*time.Second || g.buildTimeout != goTestBuildDefaultSeconds*time.Second || g.groupGrace != goTestGroupGraceDefaultSeconds {
		t.Fatalf("%+v %v", g, err)
	}
	for k, v := range map[string]string{"product_src": "", "pkg": "cmd/blockvolume", "tests": "TestA TestA", "count": "0", "run_timeout_seconds": "x", "out_dir": "", "build_timeout_seconds": "-1", "group_grace_seconds": "0"} {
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
		on("TestA-01.pgid; } || exit 97; if", ok("0 4242 0 0\n")).on("TestA-02.pgid; } || exit 97; if", ok("0 4245 0 0\n")).
		on("TestB-01.pgid; } || exit 97; if", ok("1 4243 0 0\n")).on("TestB-02.pgid; } || exit 97; if", ok("0 4244 1 0\n")).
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
			// Its own session and group (setsid; the group id is $!), its own
			// TMPDIR and GOTMPDIR, the leftover group signaled by group id.
			bashSyntax(t, c)
			// The group's leader writes its pid before it execs the test.
			// The slot first; the leader records its pid, then starts the
			// test only when the run's cancel marker is absent.
			for _, w := range []string{": >/o/runs/Test", ".launch && cd /p/cmd/blockvolume &&", "setsid sh -c '{ echo $$ >/o/runs/Test", ".pgid; } || exit 97; if [ -e /o/runs/Test",
				".cancel ]; then echo ", "ended: cancelled before start", "; exit 0; fi; exec timeout -k 30 960 /o/bin/blockvolume.test",
				"-test.v=test2json -test.count=1 -test.timeout 900s",
				"SWBLOCK_TEST_LOG_DIR=/o/logs/", ">/o/runs/", "TMPDIR=/o/tmp/Test", "GOTMPDIR=/o/tmp/Test", "</dev/null & p=$!; wait $p; rc=$?;",
				"n=$(pgrep -s $p -g $p | wc -l)", "kill -TERM -- -$p", `while [ $i -lt 10 ] && [ -n "$(pgrep -s $p -g $p)" ]`, "kill -KILL -- -$p",
				"m=$(pgrep -s $p -g $p | wc -l);", "[ $m -eq 0 ] && echo ended >>/o/runs/Test", "echo $rc $p $n $m"} {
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
	if first["pgid"] != float64(4243) || first["tmp_dir"] != "/o/tmp/TestB-01" || first["leftover_signaled"] != float64(0) {
		t.Errorf("TestB run 1's group %v", first)
	}
	second := b["per_run"].([]any)[1].(map[string]any)
	if second["outcome"] != "pass" || second["leftover_signaled"] != float64(1) || second["leftover_after_kill"] != float64(0) {
		t.Errorf("TestB run 2: a pass that left one member in its group %v", second)
	}
	// An answer that is not the four numbers fails the step (never a guess).
	bad := (&fakeNode{}).on("rev-parse HEAD", ok("abc\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
		on("go list", ok("example.com/p\n")).on("mkdir -p /o/bin", ok("")).on("go test -c", ok("")).on("-test.run", ok("0\n"))
	actx, _ = deadlineCtx(t, bad)
	if _, err := v3GoTest(context.Background(), actx, tr.Action{Node: "host", Params: params}); err == nil || !strings.Contains(err.Error(), "group id") {
		t.Errorf("an answer without the group: %v", err)
	}
	actx.History.Close()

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
	if runtime.GOOS != "linux" {
		t.Skip("each run is its own session and process group (setsid, pgrep -g, kill -- -PGID): Linux only")
	}
	for _, tool := range []string{"bash", "git", "go", "timeout", "setsid", "pgrep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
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
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestOK(t *testing.T)   { t.Log("fine") }
func TestBad(t *testing.T)  { t.Fatalf("no quorum: 1 fenced survivors, need 2") }
func TestHang(t *testing.T) { time.Sleep(time.Hour) }
func TestExit(t *testing.T) { os.Exit(0) }
func TestSkip(t *testing.T) { t.Skip("Linux only") }

// TestLeak passes and leaves a child that ignores TERM in its process
// group, its pid in $TMPDIR/leak.pid.
func TestLeak(t *testing.T) {
	c := exec.Command("sh", "-c", "trap '' TERM; echo $$ >\"$TMPDIR/leak.pid.part\"; mv \"$TMPDIR/leak.pid.part\" \"$TMPDIR/leak.pid\"; exec sleep 300")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if _, err := os.Stat(filepath.Join(os.TempDir(), "leak.pid")); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the child never wrote its pid")
}

// TestTmp writes where its temporary files go.
func TestTmp(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(os.TempDir(), "seen"), []byte(os.TempDir()+"\n"+d+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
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
	params := map[string]string{"product_src": src, "pkg": "./p", "tests": "TestOK TestBad TestHang TestExit TestSkip TestLeak TestTmp", "count": "2",
		"run_timeout_seconds": "3", "out_dir": dir + "/out", "tags": "gtcase", "group_grace_seconds": "1"}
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
	want := map[string]string{"TestOK": "pass", "TestBad": "fail", "TestHang": "timeout", "TestExit": "unknown", "TestSkip": "skip", "TestLeak": "pass", "TestTmp": "pass"}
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
			tmp := fmt.Sprintf("%s/out/tmp/%s-%02d", dir, name, int(rr["n"].(float64)))
			if rr["tmp_dir"] != tmp {
				t.Errorf("%s run %v: tmp_dir %v, want %s", name, rr["n"], rr["tmp_dir"], tmp)
			}
			pgid := int(rr["pgid"].(float64))
			// No member of the run's group remains, whatever the run did.
			if out, _ := exec.Command("pgrep", "-g", fmt.Sprint(pgid)).Output(); strings.TrimSpace(string(out)) != "" {
				t.Errorf("%s run %v: group %d still has members %q", name, rr["n"], pgid, out)
			}
			left, after := rr["leftover_signaled"], rr["leftover_after_kill"]
			switch name {
			case "TestLeak":
				// The child outlived the binary and ignored TERM: counted, then KILLed.
				if left != float64(1) || after != float64(0) {
					t.Errorf("TestLeak run %v: leftover_signaled %v, leftover_after_kill %v; want 1 and 0", rr["n"], left, after)
				}
				b, err := os.ReadFile(tmp + "/leak.pid")
				if err != nil {
					t.Fatalf("TestLeak's child pid not in its TMPDIR: %v", err)
				}
				if _, err := os.Stat("/proc/" + strings.TrimSpace(string(b))); err == nil {
					t.Errorf("TestLeak run %v: its child %s is still alive", rr["n"], strings.TrimSpace(string(b)))
				}
			case "TestTmp":
				b, err := os.ReadFile(tmp + "/seen")
				if err != nil || !strings.HasPrefix(string(b), tmp+"\n"+tmp+"/") {
					t.Errorf("TestTmp run %v: TMPDIR and t.TempDir not under %s: %q %v", rr["n"], tmp, b, err)
				}
			default:
				if left != float64(0) || after != float64(0) {
					t.Errorf("%s run %v: leftover_signaled %v, leftover_after_kill %v; want 0", name, rr["n"], left, after)
				}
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
		on("-test.run", ok("0 4242 0 0\n")).on("go tool test2json", ok(pass))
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

// bashSyntax checks a command's shell syntax (bash -n) where bash is the
// real one (not the Windows launcher).
func bashSyntax(t *testing.T, cmd string) {
	t.Helper()
	p, err := exec.LookPath("bash")
	if err != nil || (runtime.GOOS == "windows" && strings.Contains(strings.ToLower(p), `\windows\system32`)) {
		return
	}
	if out, err := exec.Command(p, "-n", "-c", cmd).CombinedOutput(); err != nil {
		t.Errorf("shell syntax of %q: %v %s", cmd, err, out)
	}
}

// cancelDuringRun is the step's context cancelled while a run is in wait:
// the run's command is killed (as node.Run's context kills the shell) and
// answers an error; every other command goes to the fake node, and the
// context each was issued under is kept.
type cancelDuringRun struct {
	*fakeNode
	cancel context.CancelFunc
	errs   map[string]error
}

func (c cancelDuringRun) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "TestA-02.pgid; } || exit 97; if") {
		c.fakeNode.Run(ctx, cmd)
		c.cancel()
		return "", "", -1, fmt.Errorf("command timed out: %w", context.Canceled)
	}
	if strings.Contains(cmd, "head -n1") {
		c.errs["cleanup"] = ctx.Err()
	}
	return c.fakeNode.Run(ctx, cmd)
}

// Cancelled while run 2's group is alive: the group is ended from Go under a
// context of its own, read from the run's .pgid file, by group id; the run
// is recorded with its pgid and what the cleanup found, then the summary,
// interrupted.
func TestGoTestStepCancelledDuringARun(t *testing.T) {
	pass := `{"Action":"pass","Test":"TestA","Elapsed":1}` + "\n"
	n := (&fakeNode{}).on("rev-parse HEAD", ok("abc\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
		on("go list", ok("example.com/p\n")).on("mkdir -p /o/bin", ok("")).on("go test -c", ok("")).
		on("head -n1 /o/runs/TestA-02.pgid", ok("4242 3 0\n")).on("TestA-01.pgid; } || exit 97; if", ok("0 4241 0 0\n")).on("go tool test2json", ok(pass))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	node := cancelDuringRun{fakeNode: n, cancel: cancel, errs: map[string]error{}}
	actx, p := deadlineCtx(t, node)
	params := map[string]string{"product_src": "/p", "pkg": "./p", "tests": "TestA", "count": "3", "run_timeout_seconds": "60", "out_dir": "/o", "group_grace_seconds": "2"}
	_, err := v3GoTest(ctx, actx, tr.Action{Node: "host", Params: params})
	actx.History.Close()
	if err == nil || !strings.Contains(err.Error(), "run 2 of TestA") {
		t.Fatalf("a step cancelled during a run: %v", err)
	}
	if e, ok := node.errs["cleanup"]; !ok || e != nil {
		t.Fatalf("the group's cleanup: issued %v, under a cancelled context: %v", ok, e)
	}
	var cleanup string
	for _, c := range n.calls {
		if strings.Contains(c, "head -n1") {
			cleanup = c
		}
	}
	bashSyntax(t, cleanup)
	// The cancel marker FIRST, then the pgid.
	for _, w := range []string{": >/o/runs/TestA-02.cancel || exit 3; p=$(head -n1 /o/runs/TestA-02.pgid 2>/dev/null); case $p in ''|*[!0-9]*|0|1) echo none; exit 0;; esac;",
		"if grep -q 'cancelled before start' /o/runs/TestA-02.pgid; then echo $p cancelled; exit 0; fi;", "grep -q '^ended' /o/runs/TestA-02.pgid", "pgrep -s $p -g $p", "kill -TERM -- -$p", "while [ $i -lt 2 ]", "kill -KILL -- -$p", "echo ended >>/o/runs/TestA-02.pgid"} {
		if !strings.Contains(cleanup, w) {
			t.Errorf("cleanup %q lacks %q", cleanup, w)
		}
	}
	recs := goTestHistory(t, p)
	var verbs []string
	for _, r := range recs {
		verbs = append(verbs, r.Verb)
	}
	if strings.Join(verbs, " ") != "go_test_run go_test_run go_test " {
		t.Fatalf("records %q", verbs)
	}
	r2 := recs[1].Result["run"].(map[string]any)
	if r2["n"] != float64(2) || r2["outcome"] != "unknown" || r2["pgid"] != float64(4242) || r2["leftover_signaled"] != float64(3) ||
		r2["leftover_after_kill"] != float64(0) || !strings.Contains(fmt.Sprint(r2["reason"]), "interrupted") || !strings.Contains(fmt.Sprint(r2["reason"]), "the group: signaled") ||
		r2["cancelled_before_start"] != nil {
		t.Errorf("the interrupted run's record %v", r2)
	}
	s := recs[2].Result
	if s["interrupted"] == nil || s["tests"].([]any)[0].(map[string]any)["runs"] != float64(2) {
		t.Errorf("summary %v", s)
	}
}

// Cancelled before the leader recorded a group (the cleanup set the marker
// and found no pid; or the leader already saw the marker): the run's record
// says cancelled before start.
func TestGoTestStepCancelledBeforeStart(t *testing.T) {
	for _, answer := range []string{"none\n", "4242 cancelled\n"} {
		pass := `{"Action":"pass","Test":"TestA","Elapsed":1}` + "\n"
		n := (&fakeNode{}).on("rev-parse HEAD", ok("abc\n")).on("status --porcelain", ok("")).on("go env GOVERSION", ok("go1.25.6\n")).
			on("go list", ok("example.com/p\n")).on("mkdir -p /o/bin", ok("")).on("go test -c", ok("")).
			on("head -n1 /o/runs/TestA-02.pgid", ok(answer)).on("TestA-01.pgid; } || exit 97; if", ok("0 4241 0 0\n")).on("go tool test2json", ok(pass))
		ctx, cancel := context.WithCancel(context.Background())
		node := cancelDuringRun{fakeNode: n, cancel: cancel, errs: map[string]error{}}
		actx, p := deadlineCtx(t, node)
		params := map[string]string{"product_src": "/p", "pkg": "./p", "tests": "TestA", "count": "3", "run_timeout_seconds": "60", "out_dir": "/o"}
		if _, err := v3GoTest(ctx, actx, tr.Action{Node: "host", Params: params}); err == nil {
			t.Fatalf("%q: no error", answer)
		}
		cancel()
		actx.History.Close()
		recs := goTestHistory(t, p)
		r2 := recs[1].Result["run"].(map[string]any)
		if r2["n"] != float64(2) || r2["cancelled_before_start"] != true || r2["leftover_signaled"] != float64(0) {
			t.Errorf("%q: the run's record %v", answer, r2)
		}
	}
}

// The teardown: every recorded group whose end is not recorded is ended by
// group id; a group already ended or never recorded is listed as such; a
// member left after the KILL, or an answer that cannot be read, fails it.
func TestGoTestTeardown(t *testing.T) {
	list := "/o/runs/TestA-01\n/o/runs/TestA-02\n/o/runs/TestB-01\n/o/runs/TestB-02\n"
	run := func(n *fakeNode) (error, map[string]any) {
		actx, p := deadlineCtx(t, n)
		_, err := v3GoTestTeardown(context.Background(), actx, tr.Action{Node: "host", Params: map[string]string{"out_dir": "/o/", "group_grace_seconds": "3"}})
		actx.History.Close()
		recs := goTestHistory(t, p)
		if len(recs) != 2 || recs[0].Verb != "go_test_teardown" {
			t.Fatalf("records %+v", recs)
		}
		return err, recs[0].Result
	}
	n := (&fakeNode{}).on("for f in /o/runs/*.launch /o/runs/*.pgid", ok(list)).on("TestA-01.pgid", ok("4300 2 0\n")).on("TestA-02.pgid", ok("4301 ended\n")).on("TestB-01.pgid", ok("none\n")).on("TestB-02.pgid", ok("4303 cancelled\n"))
	err, res := run(n)
	if err != nil || res["residue"] != float64(0) {
		t.Fatalf("%v %v", err, res)
	}
	var states []string
	for _, g := range res["groups"].([]any) {
		m := g.(map[string]any)
		states = append(states, fmt.Sprintf("%v:%v:%v:%v", m["file"], m["pgid"], m["state"], m["leftover_signaled"]))
	}
	if got := strings.Join(states, " "); got != "TestA-01:4300:signaled:2 TestA-02:4301:ended:0 TestB-01:0:none:0 TestB-02:4303:cancelled:0" {
		t.Errorf("groups %q", got)
	}
	for _, c := range n.calls {
		bashSyntax(t, c)
		if strings.Contains(c, "head -n1") && !strings.HasPrefix(c, ": >/o/runs/Test") {
			t.Errorf("the teardown reads a pgid before it sets the cancel marker: %q", c)
		}
	}
	err, res = run((&fakeNode{}).on("for f in /o/runs/*.launch /o/runs/*.pgid", ok("/o/runs/TestA-01\n")).on("TestA-01.pgid", ok("4302 1 1\n")))
	if err == nil || res["residue"] != float64(1) {
		t.Errorf("a member left after the KILL: %v %v", err, res)
	}
	err, _ = run((&fakeNode{}).on("for f in /o/runs/*.launch /o/runs/*.pgid", ok("/o/runs/TestA-01\n")).on("TestA-01.pgid", ok("what\n")))
	if err == nil {
		t.Error("an unreadable answer passed")
	}
	err, res = run((&fakeNode{}).on("for f in /o/runs/*.launch /o/runs/*.pgid", ok("")))
	if err != nil || len(res["groups"].([]any)) != 0 {
		t.Errorf("no group recorded: %v %v", err, res)
	}
}

// goTestModule writes a module with one test file (build tag gtcase) and
// commits it; its source directory.
func goTestModule(t *testing.T, dir, testSrc string) string {
	t.Helper()
	src := dir + "/src"
	files := map[string]string{"go.mod": "module example.com/gt\n\ngo 1.22\n", "p/p.go": "package p\n", "p/p_test.go": testSrc}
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
	return src
}

func linuxGroups(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds and runs a test binary")
	}
	if runtime.GOOS != "linux" {
		t.Skip("process groups (setsid, pgrep -s -g, kill -- -PGID): Linux only")
	}
	for _, tool := range []string{"bash", "git", "go", "timeout", "setsid", "pgrep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
}

func groupMembers(pgid int) string {
	out, _ := exec.Command("pgrep", "-g", fmt.Sprint(pgid)).Output()
	return strings.TrimSpace(string(out))
}

// Red control, for real: the step is cancelled while a run's test binary
// and a child that ignores TERM are alive (the shell in wait is killed, the
// group is its own session and survives it). Afterwards no member of the
// group remains, the run's pgid is in its record, the .pgid file records
// the group's end, and the teardown finds nothing left.
func TestGoTestStepCancelledEndsItsGroupForReal(t *testing.T) {
	linuxGroups(t)
	dir := filepath.ToSlash(t.TempDir())
	src := goTestModule(t, dir, `//go:build gtcase

package p

import (
	"os/exec"
	"testing"
	"time"
)

// TestHold leaves a child that ignores TERM ($TMPDIR/hold.pid) and waits.
func TestHold(t *testing.T) {
	c := exec.Command("sh", "-c", "trap '' TERM; echo $$ >\"$TMPDIR/hold.pid.part\"; mv \"$TMPDIR/hold.pid.part\" \"$TMPDIR/hold.pid\"; exec sleep 300")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
}
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := dir + "/out"
	holdPid := out + "/tmp/TestHold-01/hold.pid"
	go func() {
		for i := 0; i < 6000; i++ {
			if _, err := os.Stat(holdPid); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	actx, p := deadlineCtx(t, bashNode{})
	params := map[string]string{"product_src": src, "pkg": "./p", "tests": "TestHold", "count": "2", "run_timeout_seconds": "120",
		"out_dir": out, "tags": "gtcase", "group_grace_seconds": "2"}
	_, err := v3GoTest(ctx, actx, tr.Action{Node: "host", Params: params})
	if err == nil {
		t.Fatal("the cancelled step answered no error")
	}
	recs := goTestHistory(t, p)
	var run map[string]any
	for _, r := range recs {
		if r.Verb == "go_test_run" {
			run = r.Result["run"].(map[string]any)
		}
	}
	if run == nil {
		t.Fatalf("no run recorded: %+v", recs)
	}
	pgid := int(run["pgid"].(float64))
	if pgid <= 1 || run["outcome"] != "unknown" || run["leftover_after_kill"] != float64(0) || run["leftover_signaled"].(float64) < 2 {
		t.Fatalf("the interrupted run's record %v", run)
	}
	if m := groupMembers(pgid); m != "" {
		t.Errorf("group %d still has members %q", pgid, m)
	}
	b, err := os.ReadFile(holdPid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/proc/" + strings.TrimSpace(string(b))); err == nil {
		t.Errorf("the TERM-ignoring child %s is still alive", strings.TrimSpace(string(b)))
	}
	pg, err := os.ReadFile(out + "/runs/TestHold-01.pgid")
	if err != nil || !strings.HasPrefix(string(pg), fmt.Sprintf("%d\n", pgid)) || !strings.Contains(string(pg), "\nended\n") {
		t.Errorf("the .pgid file %q %v", pg, err)
	}
	if _, err := v3GoTestTeardown(context.Background(), actx, tr.Action{Node: "host", Params: map[string]string{"out_dir": out, "group_grace_seconds": "2"}}); err != nil {
		t.Errorf("the teardown after the cleanup: %v", err)
	}
	actx.History.Close()
}

// Red control, for real: a group a runner left (recorded in a .pgid file,
// its end not recorded, a member that ignores TERM) is ended by the
// teardown by group id: counted, KILLed, none left, its end recorded.
func TestGoTestTeardownEndsALeftGroupForReal(t *testing.T) {
	linuxGroups(t)
	out := filepath.ToSlash(t.TempDir()) + "/out"
	if err := os.MkdirAll(out+"/runs", 0o755); err != nil {
		t.Fatal(err)
	}
	f := out + "/runs/TestLeft-01.pgid"
	start := "setsid sh -c 'echo $$ >" + f + "; trap \"\" TERM; exec sleep 300' </dev/null >/dev/null 2>&1 &"
	if out, err := exec.Command("bash", "-c", start).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var pgid int
	for i := 0; i < 500 && pgid == 0; i++ {
		if b, err := os.ReadFile(f); err == nil {
			fmt.Sscan(strings.TrimSpace(string(b)), &pgid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pgid <= 1 || groupMembers(pgid) == "" {
		t.Fatalf("the left group did not start: %d", pgid)
	}
	actx, p := deadlineCtx(t, bashNode{})
	if _, err := v3GoTestTeardown(context.Background(), actx, tr.Action{Node: "host", Params: map[string]string{"out_dir": out, "group_grace_seconds": "1"}}); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	actx.History.Close()
	if m := groupMembers(pgid); m != "" {
		t.Errorf("group %d still has members %q", pgid, m)
	}
	recs := goTestHistory(t, p)
	g := recs[0].Result["groups"].([]any)[0].(map[string]any)
	if g["pgid"] != float64(pgid) || g["state"] != "signaled" || g["leftover_signaled"] != float64(1) || g["leftover_after_kill"] != float64(0) || recs[0].Result["residue"] != float64(0) {
		t.Errorf("teardown record %v", recs[0].Result)
	}
}

// Red control, for real (the late leader): the group leader is held (the
// test hook) before it records its pid; the step is cancelled while it
// holds, the teardown runs, then the leader is released. It must see the
// cancel marker and never start the test: no "started" file in the run's
// TMPDIR, its .pgid says cancelled before start, no member of its group
// remains, and the run's record says cancelled before start.
func TestGoTestLateLeaderNeverStartsForReal(t *testing.T) {
	linuxGroups(t)
	dir := filepath.ToSlash(t.TempDir())
	src := goTestModule(t, dir, `//go:build gtcase

package p

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStart(t *testing.T) {
	if err := os.WriteFile(filepath.Join(os.TempDir(), "started"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
`)
	out, release := dir+"/out", dir+"/release"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < 6000; i++ {
			if _, err := os.Stat(release + ".waiting"); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	actx, p := deadlineCtx(t, bashNode{})
	params := map[string]string{"product_src": src, "pkg": "./p", "tests": "TestStart", "count": "1", "run_timeout_seconds": "60",
		"out_dir": out, "tags": "gtcase", "group_grace_seconds": "1", "test_hold_until": release}
	if _, err := v3GoTest(ctx, actx, tr.Action{Node: "host", Params: params}); err == nil {
		t.Fatal("the cancelled step answered no error")
	}
	if _, err := v3GoTestTeardown(context.Background(), actx, tr.Action{Node: "host", Params: map[string]string{"out_dir": out, "group_grace_seconds": "1"}}); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	actx.History.Close()
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pgidFile := out + "/runs/TestStart-01.pgid"
	var pg []byte
	for i := 0; i < 1000; i++ {
		pg, _ = os.ReadFile(pgidFile)
		if strings.Contains(string(pg), "ended: cancelled before start") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(string(pg), "ended: cancelled before start") {
		t.Fatalf("the released leader's .pgid %q", pg)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(out + "/tmp/TestStart-01/started"); err == nil {
		t.Error("the test started after the step was cancelled")
	}
	var pgid int
	fmt.Sscan(strings.SplitN(string(pg), "\n", 2)[0], &pgid)
	if pgid <= 1 {
		t.Fatalf("pgid %q", pg)
	}
	if m := groupMembers(pgid); m != "" {
		t.Errorf("group %d still has members %q", pgid, m)
	}
	var run map[string]any
	var td map[string]any
	for _, r := range goTestHistory(t, p) {
		switch r.Verb {
		case "go_test_run":
			run = r.Result["run"].(map[string]any)
		case "go_test_teardown":
			td = r.Result
		}
	}
	if run == nil || run["cancelled_before_start"] != true {
		t.Errorf("the run's record %v", run)
	}
	if td == nil || td["residue"] != float64(0) {
		t.Errorf("the teardown's record %v", td)
	}
}

// Red control, for real (a receipt that cannot be written): the run's .pgid
// path is a directory, so the leader's receipt write fails. The leader must
// exit before the cancel check and before exec: the test never starts, and
// the run is recorded unknown, "not started", exit 97 (never a pass).
func TestGoTestReceiptWriteFailureNeverStartsForReal(t *testing.T) {
	linuxGroups(t)
	dir := filepath.ToSlash(t.TempDir())
	src := goTestModule(t, dir, `//go:build gtcase

package p

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStart(t *testing.T) {
	if err := os.WriteFile(filepath.Join(os.TempDir(), "started"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
`)
	out := dir + "/out"
	if err := os.MkdirAll(out+"/runs/TestStart-01.pgid", 0o755); err != nil {
		t.Fatal(err)
	}
	actx, p := deadlineCtx(t, bashNode{})
	params := map[string]string{"product_src": src, "pkg": "./p", "tests": "TestStart", "count": "1", "run_timeout_seconds": "60",
		"out_dir": out, "tags": "gtcase", "group_grace_seconds": "1"}
	_, _ = v3GoTest(context.Background(), actx, tr.Action{Node: "host", Params: params})
	actx.History.Close()
	time.Sleep(time.Second)
	if _, err := os.Stat(out + "/tmp/TestStart-01/started"); err == nil {
		t.Fatal("the test started although its receipt could not be written")
	}
	var run map[string]any
	for _, r := range goTestHistory(t, p) {
		if r.Verb == "go_test_run" {
			run = r.Result["run"].(map[string]any)
		}
	}
	if run == nil || run["outcome"] == "pass" || run["exit"] != float64(goTestReceiptFailedExit) || !strings.Contains(fmt.Sprint(run["reason"]), "not started") {
		t.Fatalf("the run's record %v", run)
	}
}
