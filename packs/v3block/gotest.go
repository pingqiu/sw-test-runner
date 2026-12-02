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
	"errors"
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
	// goTestReceiptFailedExit: the leader could not write its pgid receipt
	// and exited without starting the test (fail closed: no member of a run
	// may exist whose group id is not on disk).
	goTestReceiptFailedExit = 97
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
	PGID   int    `json:"pgid"`
	TmpDir string `json:"tmp_dir,omitempty"`
	// CancelledBeforeStart: the run's cancel marker was set before its group
	// leader recorded a group, so the leader never starts the test.
	CancelledBeforeStart bool `json:"cancelled_before_start,omitempty"`
	LeftoverSignaled     int  `json:"leftover_signaled"`
	LeftoverAfterKill    int  `json:"leftover_after_kill"`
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
	case exit == goTestReceiptFailedExit && term == "":
		r.Outcome, r.Reason = goTestUnknown, fmt.Sprintf("not started: the run's pgid receipt could not be written (exit %d)", exit)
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
	// holdUntil, a test hook (param test_hold_until, never set by a
	// scenario): each run's group leader waits, before it records its pid,
	// until this file exists (it first creates <file>.waiting).
	holdUntil string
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
	g.holdUntil = strings.TrimSpace(p["test_hold_until"])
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
				// A run cut short (the step cancelled, its command lost) is
				// recorded with its group and what its cleanup found, then
				// the summary, marked interrupted.
				if r.N != 0 {
					runs[name] = append(runs[name], r)
					_ = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "go_test_run", Result: map[string]any{
						"group": group, "pkg": g.pkg, "product_sha": sha, "test": name, "asked": g.count, "run": r,
					}})
				}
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
// read, or the step was cancelled during the run), never the test's; with
// it comes the run's record when the run was started (N set): outcome
// unknown, its group and what the group's cleanup found.
//
// The run is its own session and process group: setsid in a background job
// of a non-interactive shell (not a group leader, so setsid does not fork)
// makes the run's pid its session and group id, and every process the test
// starts stays in that group unless it leaves it itself. The shell first
// creates the run's .launch file (the slot the teardown reads), then starts
// the leader. The group's leader writes its own pid to the run's .pgid file,
// THEN looks for the run's .cancel marker: present, it appends "ended:
// cancelled before start" and exits without starting the test; absent, it
// execs the test (so no member of the group exists before its id is on
// disk). A cleanup creates the .cancel marker FIRST and THEN reads the .pgid
// file (goTestEndGroup): either the cleanup sees the pgid and ends the
// group, or the leader sees the marker and never starts. The group's end is
// appended to the .pgid file ("ended") once no member remains. TMPDIR and
// GOTMPDIR are the run's own directory, so the test's t.TempDir and the go
// command's work files land there and stay (nothing is removed). Once the
// binary has exited (by itself or by timeout's kill), the group's members
// still alive are counted and signaled by group id (goTestGroupCleanup). The
// answer's one line is: exit status, group id, members left, members left
// after the KILL.
//
// When the step is cancelled during the run, node.Run's context kills the
// waiting shell and the group survives it (its own session): the group is
// then ended from Go, under a context of its own (goTestEndGroup), read from
// the .pgid file.
func goTestOneRun(ctx context.Context, node runner, g goTestParams, bin, importPath, pkgDir, name string, n int) (goTestRun, error) {
	base := fmt.Sprintf("%s/runs/%s-%02d", g.outDir, name, n)
	logDir := fmt.Sprintf("%s/logs/%s-%02d", g.outDir, name, n)
	tmpDir := fmt.Sprintf("%s/tmp/%s-%02d", g.outDir, name, n)
	pgidFile := base + ".pgid"
	sec := int(g.runTimeout / time.Second)
	outer := sec + goTestOuterSlackSeconds
	// The group's leader: records its pid, then, unless the run's cancel
	// marker is there, becomes timeout (same pid).
	hold := ""
	if g.holdUntil != "" {
		hold = ": >" + shellQuote(g.holdUntil+".waiting") + "; while [ ! -e " + shellQuote(g.holdUntil) + " ]; do sleep 1; done; "
	}
	// A receipt that cannot be written stops the leader before the cancel
	// check and before exec: the test never starts unowned.
	leader := hold + "{ echo $$ >" + shellQuote(pgidFile) + "; } || exit " + strconv.Itoa(goTestReceiptFailedExit) +
		"; if [ -e " + shellQuote(base+".cancel") + " ]; then echo 'ended: cancelled before start' >>" + shellQuote(pgidFile) +
		"; exit 0; fi; exec" + fmt.Sprintf(" timeout -k %d %d ", goTestKillGraceSeconds, outer) + shellQuote(bin) +
		fmt.Sprintf(" -test.v=test2json -test.count=1 -test.timeout %ds -test.run ", sec) + shellQuote("^"+name+"$")
	// The product test keeps a failed test's whole daemon logs in
	// SWBLOCK_TEST_LOG_DIR (cmd/blockvolume keepFullLog).
	cmd := "mkdir -p " + shellQuote(logDir) + " " + shellQuote(tmpDir) + " && : >" + shellQuote(base+".launch") + " && cd " + shellQuote(pkgDir) + " && { " +
		"TMPDIR=" + shellQuote(tmpDir) + " GOTMPDIR=" + shellQuote(tmpDir) + " SWBLOCK_TEST_LOG_DIR=" + shellQuote(logDir) +
		" setsid sh -c " + shellQuote(leader) +
		" >" + shellQuote(base+".out") + " 2>&1 </dev/null & p=$!; wait $p; rc=$?; " +
		goTestGroupCleanup("$p", g.groupGrace) + " [ $m -eq 0 ] && echo ended >>" + shellQuote(pgidFile) + "; echo $rc $p $n $m; }"
	// The runner's own backstop, past the outer kill, its grace and the
	// leftover group's grace.
	rctx, cancel := context.WithTimeout(ctx, time.Duration(outer+goTestKillGraceSeconds+g.groupGrace)*time.Second+goTestSetupSeconds*time.Second)
	start := time.Now()
	out, stderr, code, err := node.Run(rctx, cmd)
	wall := time.Since(start)
	cancel()
	if err != nil || code != 0 {
		why := fmt.Sprintf("the run's command: exit %d %v %s", code, err, firstLine(stderr))
		r := goTestRun{N: n, Outcome: goTestUnknown, Exit: -1, WallMs: wall.Milliseconds(), ElapsedMs: wall.Milliseconds(),
			Reason: "interrupted: " + why, TmpDir: tmpDir, LogDir: logDir}
		// Not under the cancelled context: a context of its own, bounded.
		eg, gerr := goTestEndGroup(context.WithoutCancel(ctx), node, base, g.groupGrace)
		r.PGID, r.LeftoverSignaled, r.LeftoverAfterKill, r.CancelledBeforeStart = eg.PGID, eg.Signaled, eg.After, eg.CancelledBeforeStart
		if gerr != nil {
			r.Reason += "; the group's cleanup: " + gerr.Error()
		} else {
			r.Reason += "; the group: " + eg.State
		}
		return r, errors.New(why)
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

// goTestGroupCleanup is the shell that ends the process group whose id is p
// (a shell word: the run's pid, which is its session id too). Members are
// counted by session and group id both (pgrep -s p -g p), so a group of
// that number in another session is never counted. When any remain: TERM to
// the group (kill -- -p), a wait of up to grace seconds while any remain,
// KILL to the group if any still do, and a count again. Never by name. It
// sets n (members found) and m (members left after the KILL).
func goTestGroupCleanup(p string, grace int) string {
	alive := "pgrep -s " + p + " -g " + p
	return "n=$(" + alive + " | wc -l); if [ $n -gt 0 ]; then kill -TERM -- -" + p + " 2>/dev/null; i=0;" +
		fmt.Sprintf(" while [ $i -lt %d ] && [ -n \"$(%s)\" ]; do sleep 1; i=$((i+1)); done;", grace, alive) +
		" if [ -n \"$(" + alive + ")\" ]; then kill -KILL -- -" + p + " 2>/dev/null; sleep 1; fi; fi; m=$(" + alive + " | wc -l);"
}

// goTestGroupEnd is what ending one run's group found: its id (0: no group
// was recorded), its state (none: no group recorded when the cancel marker
// was set, so the leader will not start the test; cancelled: the leader saw
// the marker and did not start it; ended: its end was already recorded;
// clean: no member was alive; signaled: members were signaled), whether the
// run was cancelled before it started (none, cancelled), the members
// signaled and those left after the KILL.
type goTestGroupEnd struct {
	File                 string `json:"file,omitempty"`
	PGID                 int    `json:"pgid"`
	State                string `json:"state"`
	CancelledBeforeStart bool   `json:"cancelled_before_start"`
	Signaled             int    `json:"leftover_signaled"`
	After                int    `json:"leftover_after_kill"`
}

// goTestEndGroup ends one run's group (base: the run's path without an
// extension), under its own bounded context. FIRST it creates the run's
// .cancel marker, THEN it reads the .pgid file: no pid there yet, the leader
// will see the marker and never start the test; a pid whose end is recorded
// ("ended", or "ended: cancelled before start"), nothing to do; else the
// group is ended by group id only (goTestGroupCleanup) and "ended" appended
// once no member remains. An id that is not a number above 1 is never
// signaled (kill -- -1 would reach every process of the user).
func goTestEndGroup(ctx context.Context, node runner, base string, grace int) (goTestGroupEnd, error) {
	pgidFile := base + ".pgid"
	c, cancel := context.WithTimeout(ctx, time.Duration(grace)*time.Second+goTestSetupSeconds*time.Second)
	defer cancel()
	f := shellQuote(pgidFile)
	cmd := ": >" + shellQuote(base+".cancel") + " || exit 3; " +
		"p=$(head -n1 " + f + " 2>/dev/null); case $p in ''|*[!0-9]*|0|1) echo none; exit 0;; esac; " +
		"if grep -q 'cancelled before start' " + f + "; then echo $p cancelled; exit 0; fi; " +
		"if grep -q '^ended' " + f + "; then echo $p ended; exit 0; fi; " +
		goTestGroupCleanup("$p", grace) + " [ $m -eq 0 ] && echo ended >>" + f + "; echo $p $n $m"
	out, stderr, code, err := node.Run(c, cmd)
	if err != nil || code != 0 {
		return goTestGroupEnd{File: pgidFile}, fmt.Errorf("%s: exit %d %v %s", pgidFile, code, err, firstLine(stderr))
	}
	w := strings.Fields(out)
	e := goTestGroupEnd{File: pgidFile}
	switch {
	case len(w) == 1 && w[0] == "none":
		e.State, e.CancelledBeforeStart = "none", true
		return e, nil
	case len(w) == 2 && w[1] == "cancelled":
		e.PGID, err = strconv.Atoi(w[0])
		e.State, e.CancelledBeforeStart = "cancelled", true
	case len(w) == 2 && w[1] == "ended":
		e.PGID, err = strconv.Atoi(w[0])
		e.State = "ended"
	case len(w) == 3:
		if e.PGID, err = strconv.Atoi(w[0]); err == nil {
			if e.Signaled, err = strconv.Atoi(w[1]); err == nil {
				e.After, err = strconv.Atoi(w[2])
			}
		}
		e.State = "clean"
		if e.Signaled > 0 {
			e.State = "signaled"
		}
	default:
		err = fmt.Errorf("not none, <pgid> cancelled, <pgid> ended or <pgid> <found> <left>")
	}
	if err != nil {
		return e, fmt.Errorf("%s: the answer %q: %v", pgidFile, strings.TrimSpace(out), err)
	}
	return e, nil
}

// v3GoTestTeardown ends every run a v3_go_test step under out_dir launched
// (runs/*.launch, and runs/*.pgid), its .pgid there or not yet
// (goTestEndGroup: the .cancel marker first, then the group by group id
// only): the always-run teardown, for a group a cancelled or crashed runner
// left, or a leader that has not recorded its group yet. One observe record go_test_teardown lists each
// group and the residue (members still alive after the KILL); the step
// fails when any remain, or when a group could not be read or ended.
func v3GoTestTeardown(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	outDir := strings.TrimRight(strings.TrimSpace(act.Params["out_dir"]), "/")
	if outDir == "" {
		return nil, fmt.Errorf("v3_go_test_teardown: out_dir is required")
	}
	grace := goTestGroupGraceDefaultSeconds
	if v := strings.TrimSpace(act.Params["group_grace_seconds"]); v != "" {
		b, err := strconv.Atoi(v)
		if err != nil || b < 1 {
			return nil, fmt.Errorf("v3_go_test_teardown: group_grace_seconds %q is not a positive whole number", v)
		}
		grace = b
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_go_test_teardown: %w", err)
	}
	lctx, lcancel := context.WithTimeout(ctx, goTestSetupSeconds*time.Second)
	runsDir := shellQuote(outDir + "/runs")
	out, stderr, code, err := node.Run(lctx, "for f in "+runsDir+"/*.launch "+runsDir+"/*.pgid; do [ -f \"$f\" ] && echo \"${f%.*}\"; done | sort -u")
	lcancel()
	if err != nil || code != 0 {
		return nil, fmt.Errorf("v3_go_test_teardown: listing %s/runs: exit %d %v %s", outDir, code, err, firstLine(stderr))
	}
	var groups []goTestGroupEnd
	var bad []string
	residue := 0
	for _, f := range strings.Split(strings.TrimSpace(out), "\n") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		e, err := goTestEndGroup(ctx, node, f, grace)
		e.File = path.Base(f)
		if err != nil {
			bad = append(bad, err.Error())
			e.State = "unreadable"
		}
		residue += e.After
		groups = append(groups, e)
	}
	if groups == nil {
		groups = []goTestGroupEnd{}
	}
	actx.Log("  v3_go_test_teardown: %d recorded group(s), residue %d", len(groups), residue)
	if actx.History != nil {
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "go_test_teardown", Result: map[string]any{
			"groups": groups, "residue": residue, "errors": bad,
		}}); err != nil {
			return nil, err
		}
	}
	if residue > 0 || len(bad) > 0 {
		return nil, fmt.Errorf("v3_go_test_teardown: %d member(s) of recorded groups alive after the KILL; %s", residue, strings.Join(bad, "; "))
	}
	return map[string]string{"value": fmt.Sprint(len(groups))}, nil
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
