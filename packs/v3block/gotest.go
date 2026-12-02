package v3block

// v3_go_test: named tests of the product, each run count times, each run in
// its own process, read from the go toolchain's own typed test output
// (test2json events), never from text. The nightly row that gates on the
// product's tests that do not gate its shared CI (scenarios/v3block/
// nightly-gotest.yaml; checker GT).
//
// A run is isolated as the product's CI isolates a named process-level test
// (.github/scripts/run-named-tests.sh, .github/workflows/test.yml, job
// process): the package's test binary is built once (go test -c with the
// scenario's build tags), and every run is its own process of it, started
// in the package directory with -test.v=test2json -test.count=1
// -test.timeout T -test.run '^Name$' under timeout -k 30, its output
// converted by go tool test2json -t -p <import path>. A panic or a hang of
// one run ends with its process; the next run is a new one. Two differences
// from the CI: the outer kill fires T + 60 s after the start, not at T, so
// the test binary's own -test.timeout fires first and prints the goroutines
// of a hung test; and, for a shared lab box, each run is its own session and
// process group with its own TMPDIR, and any member of its group still
// alive after the binary exits (a leaked child) is signaled by group id,
// TERM then KILL, and counted in the run's record (goTestOneRun).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	// goTestKillGraceSeconds: timeout -k, the KILL after the outer TERM (the
	// product CI's run-named-tests.sh uses the same 30).
	goTestKillGraceSeconds = 30
	// goTestOuterSlackSeconds: the outer kill fires this long after the test
	// binary's own -test.timeout, so the binary's timeout fires first.
	goTestOuterSlackSeconds = 60
	// goTestSetupSeconds bounds each setup command (git rev-parse, go env,
	// go list, mkdir) and each test2json conversion.
	goTestSetupSeconds = 120
	// goTestBuildDefaultSeconds bounds the test binary's build when the step
	// gives no build_timeout_seconds.
	goTestBuildDefaultSeconds = 900
	// goTestGroupGraceDefaultSeconds: after the TERM to a run's leftover
	// group members, the wait before the KILL, when the step gives no
	// group_grace_seconds.
	goTestGroupGraceDefaultSeconds = 10
	// goTestTailLines: the output lines kept of a run that did not pass.
	goTestTailLines = 20
)

// The run outcomes a go_test record carries.
const (
	goTestPass    = "pass"
	goTestFail    = "fail"
	goTestSkip    = "skip"
	goTestTimeout = "timeout"
	goTestUnknown = "unknown"
)

// goTestEvent is one test2json event (cmd/test2json: Time, Action,
// Package, Test, Elapsed in seconds, Output).
type goTestEvent struct {
	Action  string   `json:"Action"`
	Test    string   `json:"Test"`
	Elapsed *float64 `json:"Elapsed"`
	Output  string   `json:"Output"`
}

// goTestRun is one run's result as recorded.
type goTestRun struct {
	N         int      `json:"n"`
	Outcome   string   `json:"outcome"`
	ElapsedMs int64    `json:"elapsed_ms"`
	WallMs    int64    `json:"wall_ms"`
	Exit      int      `json:"exit"`
	Reason    string   `json:"reason,omitempty"`
	ErrorLine string   `json:"error_line,omitempty"`
	Tail      []string `json:"tail,omitempty"`
	Events    string   `json:"events,omitempty"`
	LogDir    string   `json:"log_dir,omitempty"`
	// The run's own process group (its session, started by setsid: the
	// group id is the run's pid), its TMPDIR, and the members of its group
	// still alive once the test binary had exited: signaled (TERM, then
	// KILL after the grace), and still there after the KILL.
	PGID              int    `json:"pgid"`
	TmpDir            string `json:"tmp_dir,omitempty"`
	LeftoverSignaled  int    `json:"leftover_signaled"`
	LeftoverAfterKill int    `json:"leftover_after_kill"`
}

// testing's location prefix of a t.Log, t.Error or t.Fatal line
// ("    file_test.go:123: "), the start of a failing test's own message.
var goTestLocated = regexp.MustCompile(`^\s+[\w.\-/]+\.go:\d+: `)

// A top-level test name, as -test.run '^Name$' matches it exactly.
var goTestName = regexp.MustCompile(`^Test[A-Za-z0-9_]*$`)

// parseGoTestEvents reads a test2json stream: one JSON event per line. A
// line that is not an event is counted, not read.
func parseGoTestEvents(stream string) ([]goTestEvent, int) {
	var evs []goTestEvent
	bad := 0
	sc := bufio.NewScanner(strings.NewReader(stream))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e goTestEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Action == "" {
			bad++
			continue
		}
		evs = append(evs, e)
	}
	return evs, bad
}

// ofTest says whether an event belongs to the named test (or a subtest of it).
func ofTest(e goTestEvent, name string) bool {
	return e.Test == name || strings.HasPrefix(e.Test, name+"/")
}

// classifyGoTestRun maps one run's process to its outcome, from the test's
// own terminal event (Action pass, fail or skip with Test the name), the
// process's exit status and its wall time against the binary's timeout:
//   - exit 124 or 137 (timeout's TERM, then KILL): timeout, whatever the events;
//   - a fail event: fail;
//   - a pass event and exit 0: pass; a pass event and another exit: unknown
//     (the product CI needs both: a test that passes and then fails on its
//     way out is not a pass);
//   - a skip event and exit 0: skip; with another exit: unknown;
//   - no terminal event: timeout when the process ran the binary's whole
//     -test.timeout (it panics with no event for the test), else unknown
//     (a panic, an os.Exit, a crash, a name that matched no test).
//
// elapsed_ms is the test's own Elapsed when it has a terminal event, else
// the process's wall time.
func classifyGoTestRun(evs []goTestEvent, name string, exit int, wall, binTimeout time.Duration) goTestRun {
	r := goTestRun{Exit: exit, WallMs: wall.Milliseconds(), ElapsedMs: wall.Milliseconds()}
	term := ""
	for _, e := range evs {
		if e.Test != name {
			continue
		}
		switch e.Action {
		case "pass", "fail", "skip":
			term = e.Action
			if e.Elapsed != nil {
				r.ElapsedMs = int64(*e.Elapsed * 1000)
			}
		}
	}
	switch {
	case exit == 124 || exit == 137:
		r.Outcome, r.Reason = goTestTimeout, fmt.Sprintf("killed by the run timeout (exit %d)", exit)
	case term == "fail":
		r.Outcome = goTestFail
	case term == "pass" && exit == 0:
		r.Outcome = goTestPass
	case term == "pass":
		r.Outcome, r.Reason = goTestUnknown, fmt.Sprintf("a pass event, then exit %d", exit)
	case term == "skip" && exit == 0:
		r.Outcome = goTestSkip
	case term == "skip":
		r.Outcome, r.Reason = goTestUnknown, fmt.Sprintf("a skip event, then exit %d", exit)
	case wall >= binTimeout:
		r.Outcome, r.Reason = goTestTimeout, fmt.Sprintf("no event for the test, the process ran %.3fs (the test binary's timeout %s)", wall.Seconds(), binTimeout)
	default:
		r.Outcome, r.Reason = goTestUnknown, fmt.Sprintf("the process exited %d with no pass or fail event for the test", exit)
	}
	if r.Outcome != goTestPass {
		r.Tail, r.ErrorLine = goTestOutput(evs, name, r.Outcome)
	}
	return r
}

// goTestOutput is the last goTestTailLines output lines of the test (all
// output when the test printed none past its === RUN line) and its first
// error line: the first located line (testing's file.go:N: prefix) of a
// fail, the first panic line of a timeout or an unknown, each falling back
// to the other.
func goTestOutput(evs []goTestEvent, name, outcome string) ([]string, string) {
	var own, all []string
	for _, e := range evs {
		if e.Action != "output" {
			continue
		}
		lines := strings.Split(strings.TrimRight(e.Output, "\n"), "\n")
		all = append(all, lines...)
		if ofTest(e, name) {
			own = append(own, lines...)
		}
	}
	lines := own
	if len(own) <= 1 {
		lines = all
	}
	tail := lines
	if len(tail) > goTestTailLines {
		tail = tail[len(tail)-goTestTailLines:]
	}
	located, panicked := "", ""
	for _, l := range lines {
		if located == "" && goTestLocated.MatchString(l) {
			located = strings.TrimSpace(l)
		}
		if panicked == "" && strings.HasPrefix(l, "panic: ") {
			panicked = strings.TrimSpace(l)
		}
	}
	first := located
	if outcome != goTestFail || first == "" {
		if panicked != "" {
			first = panicked
		} else {
			first = located
		}
	}
	return append([]string(nil), tail...), first
}

// goTestParams are the step's parameters, checked.
type goTestParams struct {
	src, pkg, tags, outDir, runnerSrc string
	tests                             []string
	count                             int
	runTimeout, buildTimeout          time.Duration
	groupGrace                        int // seconds
}

func readGoTestParams(p map[string]string) (goTestParams, error) {
	var g goTestParams
	g.src = strings.TrimRight(strings.TrimSpace(p["product_src"]), "/")
	g.pkg = strings.TrimSpace(p["pkg"])
	g.tests = strings.Fields(p["tests"])
	g.tags = strings.TrimSpace(p["tags"])
	g.outDir = strings.TrimRight(strings.TrimSpace(p["out_dir"]), "/")
	g.runnerSrc = strings.TrimRight(strings.TrimSpace(p["runner_src"]), "/")
	if g.src == "" || g.pkg == "" || len(g.tests) == 0 || g.outDir == "" {
		return g, fmt.Errorf("product_src, pkg, tests and out_dir are required")
	}
	if !strings.HasPrefix(g.pkg, "./") || strings.Contains(g.pkg, "..") || strings.HasSuffix(g.pkg, "/...") {
		return g, fmt.Errorf("pkg %q: one package directory under product_src, as ./dir", g.pkg)
	}
	seen := map[string]bool{}
	for _, n := range g.tests {
		if !goTestName.MatchString(n) || seen[n] {
			return g, fmt.Errorf("tests: %q is not a top-level test name, or named twice", n)
		}
		seen[n] = true
	}
	n, err := strconv.Atoi(strings.TrimSpace(p["count"]))
	if err != nil || n < 1 {
		return g, fmt.Errorf("count %q: a whole number of runs, at least 1", p["count"])
	}
	g.count = n
	sec, err := strconv.Atoi(strings.TrimSpace(p["run_timeout_seconds"]))
	if err != nil || sec < 1 {
		return g, fmt.Errorf("run_timeout_seconds %q is not a positive whole number", p["run_timeout_seconds"])
	}
	g.runTimeout = time.Duration(sec) * time.Second
	g.buildTimeout = goTestBuildDefaultSeconds * time.Second
	if v := strings.TrimSpace(p["build_timeout_seconds"]); v != "" {
		b, err := strconv.Atoi(v)
		if err != nil || b < 1 {
			return g, fmt.Errorf("build_timeout_seconds %q is not a positive whole number", v)
		}
		g.buildTimeout = time.Duration(b) * time.Second
	}
	g.groupGrace = goTestGroupGraceDefaultSeconds
	if v := strings.TrimSpace(p["group_grace_seconds"]); v != "" {
		b, err := strconv.Atoi(v)
		if err != nil || b < 1 {
			return g, fmt.Errorf("group_grace_seconds %q is not a positive whole number", v)
		}
		g.groupGrace = b
	}
	return g, nil
}

// v3GoTest runs each named test count times, round by round (each test once
// per round, so a slow drift of the box falls on every test alike), each run
// its own process (see the file comment). It writes one observe record
// go_test_run per run as soon as the run ends (an interrupted step still
// leaves what it measured) and, at the end, one observe record go_test with
// the product's commit, the go version and every run of every test. A run's
// outcome is the go toolchain's typed event for the test (classifyGoTestRun);
// the verdict is GT's, so the step itself fails only when it could not
// measure: bad params, an unreadable product tree, a failed build (recorded
// first, with no runs), or the step's context ending (recorded first, with
// the runs it made).
func v3GoTest(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_go_test: no history (a run bundle is needed)")
	}
	g, err := readGoTestParams(act.Params)
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: %w", err)
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: %w", err)
	}
	setup := func(cmd string) (string, error) {
		c, cancel := context.WithTimeout(ctx, goTestSetupSeconds*time.Second)
		defer cancel()
		out, stderr, code, err := node.Run(c, cmd)
		if err != nil || code != 0 {
			return "", fmt.Errorf("%s: exit %d %v %s", cmd, code, err, firstLine(stderr))
		}
		return strings.TrimSpace(out), nil
	}
	inSrc := "cd " + shellQuote(g.src) + " && "
	tagArg := ""
	if g.tags != "" {
		tagArg = " -tags " + shellQuote(g.tags)
	}
	sha, err := setup("git -C " + shellQuote(g.src) + " rev-parse HEAD")
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: the product's commit: %w", err)
	}
	dirtyOut, err := setup("git -C " + shellQuote(g.src) + " status --porcelain --untracked-files=no")
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: the product tree's state: %w", err)
	}
	goVersion, err := setup(inSrc + "go env GOVERSION")
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: the go version: %w", err)
	}
	importPath, err := setup(inSrc + "go list" + tagArg + " -f '{{.ImportPath}}' " + shellQuote(g.pkg))
	if err != nil {
		return nil, fmt.Errorf("v3_go_test: the package: %w", err)
	}
	if _, err := setup("mkdir -p " + shellQuote(g.outDir+"/bin") + " " + shellQuote(g.outDir+"/runs") + " " + shellQuote(g.outDir+"/logs") + " " + shellQuote(g.outDir+"/tmp")); err != nil {
		return nil, fmt.Errorf("v3_go_test: out_dir: %w", err)
	}
	group := fmt.Sprintf("%s-%d", path.Base(g.pkg), time.Now().UnixNano())
	summary := map[string]any{
		"group": group, "pkg": g.pkg, "import_path": importPath, "product_sha": sha, "product_dirty": dirtyOut != "",
		"go_version": goVersion, "tags": g.tags, "count": g.count, "run_timeout_seconds": int(g.runTimeout / time.Second),
		"isolation":           "one process of the package's test binary per run, its own session and process group (setsid) and TMPDIR: -test.count=1 -test.run '^Name$', its own -test.timeout, under timeout -k; the group's leftover members signaled by group id",
		"group_grace_seconds": g.groupGrace,
		"out_dir":             g.outDir,
	}
	if g.runnerSrc != "" {
		if rs, err := setup("git -C " + shellQuote(g.runnerSrc) + " rev-parse HEAD"); err == nil {
			summary["runner_sha"] = rs
		} else {
			summary["runner_sha_error"] = err.Error()
		}
	}
	runs := map[string][]goTestRun{}
	write := func(extra map[string]any) error {
		res := map[string]any{}
		for k, v := range summary {
			res[k] = v
		}
		for k, v := range extra {
			res[k] = v
		}
		tests := make([]map[string]any, 0, len(g.tests))
		for _, name := range g.tests {
			c := map[string]int{}
			for _, r := range runs[name] {
				c[r.Outcome]++
			}
			per := runs[name]
			if per == nil {
				per = []goTestRun{}
			}
			tests = append(tests, map[string]any{"test": name, "asked": g.count, "runs": len(runs[name]),
				"pass": c[goTestPass], "fail": c[goTestFail], "skip": c[goTestSkip], "timeout": c[goTestTimeout], "unknown": c[goTestUnknown],
				"per_run": per})
		}
		res["tests"] = tests
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "go_test", Result: res})
	}
	bin := g.outDir + "/bin/" + path.Base(g.pkg) + ".test"
	bctx, bcancel := context.WithTimeout(ctx, g.buildTimeout)
	_, berr, bcode, bRunErr := node.Run(bctx, inSrc+"go test -c"+tagArg+" -o "+shellQuote(bin)+" "+shellQuote(g.pkg))
	bcancel()
	if bRunErr != nil || bcode != 0 {
		why := fmt.Sprintf("go test -c: exit %d %v %s", bcode, bRunErr, lastLines(berr, 5))
		if err := write(map[string]any{"build_error": why}); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("v3_go_test: the test binary did not build: %s", why)
	}
	pkgDir := g.src + "/" + strings.TrimPrefix(g.pkg, "./")
	for n := 1; n <= g.count; n++ {
		for _, name := range g.tests {
			if ctx.Err() != nil {
				_ = write(map[string]any{"interrupted": ctx.Err().Error()})
				return nil, fmt.Errorf("v3_go_test: interrupted before run %d of %s: %w", n, name, ctx.Err())
			}
			r, err := goTestOneRun(ctx, node, g, bin, importPath, pkgDir, name, n)
			if err != nil {
				_ = write(map[string]any{"interrupted": err.Error()})
				return nil, fmt.Errorf("v3_go_test: run %d of %s: %w", n, name, err)
			}
			runs[name] = append(runs[name], r)
			actx.Log("  v3_go_test: %s run %d/%d: %s (%d ms, exit %d)", name, n, g.count, r.Outcome, r.ElapsedMs, r.Exit)
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "go_test_run", Result: map[string]any{
				"group": group, "pkg": g.pkg, "product_sha": sha, "test": name, "asked": g.count, "run": r,
			}}); err != nil {
				return nil, err
			}
		}
	}
	if err := write(nil); err != nil {
		return nil, err
	}
	return map[string]string{"value": g.outDir}, nil
}

// goTestOneRun runs the test once in its own process and reads its events.
// An error is the runner's (the command could not be issued or its answer
// read), never the test's.
//
// The run is its own session and process group: setsid in a background job
// of a non-interactive shell (not a group leader, so setsid does not fork)
// makes the run's pid its session and group id, and every process the test
// starts stays in that group unless it leaves it itself. TMPDIR and GOTMPDIR
// are the run's own directory, so the test's t.TempDir and the go command's
// work files land there and stay (nothing is removed). Once the binary has
// exited (by itself or by timeout's kill), the members of the group still
// alive are counted by group id (pgrep -g), signaled by group id (kill --
// -PGID: TERM, then KILL after the grace), and counted again; never by name.
// The answer's one line is: exit status, group id, members left, members
// left after the KILL.
func goTestOneRun(ctx context.Context, node runner, g goTestParams, bin, importPath, pkgDir, name string, n int) (goTestRun, error) {
	base := fmt.Sprintf("%s/runs/%s-%02d", g.outDir, name, n)
	logDir := fmt.Sprintf("%s/logs/%s-%02d", g.outDir, name, n)
	tmpDir := fmt.Sprintf("%s/tmp/%s-%02d", g.outDir, name, n)
	sec := int(g.runTimeout / time.Second)
	outer := sec + goTestOuterSlackSeconds
	// The product test keeps a failed test's whole daemon logs in
	// SWBLOCK_TEST_LOG_DIR (cmd/blockvolume keepFullLog).
	cmd := "mkdir -p " + shellQuote(logDir) + " " + shellQuote(tmpDir) + " && cd " + shellQuote(pkgDir) + " && { " +
		"TMPDIR=" + shellQuote(tmpDir) + " GOTMPDIR=" + shellQuote(tmpDir) + " SWBLOCK_TEST_LOG_DIR=" + shellQuote(logDir) +
		fmt.Sprintf(" setsid timeout -k %d %d ", goTestKillGraceSeconds, outer) + shellQuote(bin) +
		fmt.Sprintf(" -test.v=test2json -test.count=1 -test.timeout %ds -test.run ", sec) + shellQuote("^"+name+"$") +
		" >" + shellQuote(base+".out") + " 2>&1 </dev/null & p=$!; wait $p; rc=$?;" +
		" n=$(pgrep -g $p | wc -l); if [ $n -gt 0 ]; then kill -TERM -- -$p 2>/dev/null; i=0;" +
		fmt.Sprintf(" while [ $i -lt %d ] && kill -0 -- -$p 2>/dev/null; do sleep 1; i=$((i+1)); done;", g.groupGrace) +
		" kill -KILL -- -$p 2>/dev/null; sleep 1; fi; m=$(pgrep -g $p | wc -l); echo $rc $p $n $m; }"
	// The runner's own backstop, past the outer kill, its grace and the
	// leftover group's grace.
	rctx, cancel := context.WithTimeout(ctx, time.Duration(outer+goTestKillGraceSeconds+g.groupGrace)*time.Second+goTestSetupSeconds*time.Second)
	start := time.Now()
	out, stderr, code, err := node.Run(rctx, cmd)
	wall := time.Since(start)
	cancel()
	if err != nil || code != 0 {
		return goTestRun{}, fmt.Errorf("the run's command: exit %d %v %s", code, err, firstLine(stderr))
	}
	f := strings.Fields(out)
	nums := make([]int, len(f))
	for i, w := range f {
		if nums[i], err = strconv.Atoi(w); err != nil {
			break
		}
	}
	if len(f) != 4 || err != nil || nums[1] <= 0 {
		return goTestRun{}, fmt.Errorf("the run's answer %q is not: exit status, group id, members left, members left after the kill", strings.TrimSpace(out))
	}
	exit := nums[0]
	group := goTestRun{PGID: nums[1], TmpDir: tmpDir, LeftoverSignaled: nums[2], LeftoverAfterKill: nums[3]}
	cctx, ccancel := context.WithTimeout(ctx, goTestSetupSeconds*time.Second)
	events, cerr, ccode, err := node.Run(cctx, "go tool test2json -t -p "+shellQuote(importPath)+" <"+shellQuote(base+".out")+" >"+shellQuote(base+".json")+" && cat "+shellQuote(base+".json"))
	ccancel()
	if err != nil || ccode != 0 {
		r := group
		r.N, r.Outcome, r.Exit, r.WallMs, r.ElapsedMs = n, goTestUnknown, exit, wall.Milliseconds(), wall.Milliseconds()
		r.Reason, r.LogDir = fmt.Sprintf("test2json: exit %d %v %s", ccode, err, firstLine(cerr)), logDir
		if exit == 124 || exit == 137 {
			r.Outcome = goTestTimeout
		}
		return r, nil
	}
	evs, bad := parseGoTestEvents(events)
	r := classifyGoTestRun(evs, name, exit, wall, g.runTimeout)
	r.N, r.Events, r.LogDir = n, base+".json", logDir
	r.PGID, r.TmpDir, r.LeftoverSignaled, r.LeftoverAfterKill = group.PGID, group.TmpDir, group.LeftoverSignaled, group.LeftoverAfterKill
	if bad > 0 {
		r.Reason = strings.TrimPrefix(r.Reason+fmt.Sprintf("; %d line(s) not test2json events", bad), "; ")
	}
	return r, nil
}

// lastLines is the last n non-empty lines of s, joined by " | ".
func lastLines(s string, n int) string {
	var ls []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ls = append(ls, l)
		}
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, " | ")
}
