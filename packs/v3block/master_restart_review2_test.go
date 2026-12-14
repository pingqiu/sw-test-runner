package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Controls of the await's coverage (master restart at scale, review round
// 2): a whole-window answer ("stayed W", "did not come back within W") only
// when readable tries covered the window; a cancelled, partly unreadable or
// late observation says what it covered and stays unknown. Each control
// goes through the await record AND the table (scenarios/v3block/mr-table.py
// on the same history).

type coverageRun struct {
	out  map[string]string
	rec  map[string]any
	hist string
}

// coverageAwait is awaitScripted with a context the tries may cancel
// (cancel is set before the first try), on the wall clock.
func coverageAwait(t *testing.T, tries []func(*tr.ActionContext, context.CancelFunc) error, params map[string]string) coverageRun {
	t.Helper()
	return coverageAwaitStepped(t, tries, params, 0)
}

// probeStep is how long each try of a stepped await takes on the await's
// clock: at a 1 s window the await dispatches tries at 0, 200 and 400 ms
// and no fourth (400 ms left is less than twice a probe and 50 ms), so the
// last try ends 400 ms before the window's end whatever the host's speed.
const probeStep = 200 * time.Millisecond

// coverageAwaitStepped is coverageAwait with, when step > 0, the await's
// clock (nowFn) frozen and moved forward only by the probe, step per try
// (#437): which tries are dispatched, and whether one ended after the
// bound, is decided by the probe alone, not by how fast the host ran it.
// Only a host pause longer than a try's whole remaining window (at least
// 600 ms at probeStep) can still cut a try.
func coverageAwaitStepped(t *testing.T, tries []func(*tr.ActionContext, context.CancelFunc) error, params map[string]string, step time.Duration) coverageRun {
	t.Helper()
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spent := time.Duration(0)
	if step > 0 {
		defer func(f func() time.Time) { nowFn = f }(nowFn)
		base := time.Now()
		nowFn = func() time.Time { return base.Add(spent) }
	}
	i := 0
	awaitObserve = func(string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, _ tr.Action) (map[string]string, error) {
			f := tries[min(i, len(tries)-1)]
			i++
			spent += step
			return map[string]string{"value": "observed"}, f(actx, cancel)
		}
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	// The stop, the table's t = 0, then the start value.
	seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "Env.Kill", Verb: "kill", Args: map[string]any{"process": "blockmaster"}})
	_ = h.Complete(seq, tr.OutcomeOK, nil)
	if err := readyObs(actx, "true"); err != nil {
		t.Fatal(err)
	}
	ps := map[string]string{"volume": "v1", "observe": "v3_op_ready", "field": "status.ready", "start": "last", "within_seconds": "1", "every_seconds": "0"}
	for k, v := range params {
		ps[k] = v
	}
	out, rerr := v3OpAwait(ctx, actx, tr.Action{Params: ps})
	if rerr != nil {
		t.Fatal(rerr)
	}
	h.Close()
	return coverageRun{out: out, rec: awaitRecord(t, records(t, p)), hist: p}
}

func tryOf(v string) func(*tr.ActionContext, context.CancelFunc) error {
	return func(actx *tr.ActionContext, _ context.CancelFunc) error { return readyObs(actx, v) }
}

// tableRow runs the table on the history and answers its one volume row.
func tableRow(t *testing.T, hist string) map[string]any {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the table is not run")
		}
	}
	out := filepath.Join(t.TempDir(), "t.json")
	cmd := exec.Command(py, "-I", "../../scenarios/v3block/mr-table.py", hist, "--json", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mr-table.py: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var tab struct {
		Volumes []map[string]any `json:"volumes"`
	}
	if err := json.Unmarshal(b, &tab); err != nil || len(tab.Volumes) != 1 {
		t.Fatalf("table %s: %v", b, err)
	}
	return tab.Volumes[0]
}

// The complete-window twin: every try readable and true for the whole
// window: "stayed true for 1s", coverage complete, the table's "kept". On
// the probe's clock (#437): exactly three tries, all read, none cut at the
// bound, then the window's rest waited out without a dispatch.
func TestAwaitCoverageCompleteWindowIsKept(t *testing.T) {
	r := coverageAwaitStepped(t, []func(*tr.ActionContext, context.CancelFunc) error{tryOf("true")}, nil, probeStep)
	if r.out["value"] != tr.OutcomeUnknown || r.rec["coverage"] != "complete" || r.rec["termination"] != "elapsed" ||
		!strings.Contains(fmt.Sprint(r.rec["why"]), "stayed true for 1s") {
		t.Fatalf("complete window: %v coverage %v termination %v why %v", r.out, r.rec["coverage"], r.rec["termination"], r.rec["why"])
	}
	if r.rec["tries"] != float64(3) || r.rec["readable"] != float64(3) || r.rec["late_tries"] != float64(0) || r.rec["not_dispatched"] == nil {
		t.Fatalf("complete window: tries %v readable %v late %v not_dispatched %v, want 3, 3, 0, set", r.rec["tries"], r.rec["readable"], r.rec["late_tries"], r.rec["not_dispatched"])
	}
	if row := tableRow(t, r.hist); row["readiness"] != "kept" {
		t.Fatalf("table: %v", row)
	}
}

// The complete-window twin on a slow host (issue #437): every try is
// readable and true, but the host pauses a probe for 300 ms of real time
// (scheduling under load, not a product answer). The claim "readable true
// tries over the whole window give complete" must not depend on the
// host's speed: the twin's tries must keep off the window's end, so a host
// pause can never turn one of them into a try cut at the bound. Two
// shapes: every try paused, and only the tries in the window's last 300 ms
// on the await's clock (the shape of the failure: 518 of 519 read). On the
// probe's clock no try is dispatched in the last 300 ms at all (the second
// shape pauses none: the property itself), and a 300 ms pause of every try
// is half the least time any try has left.
func TestAwaitCoverageCompleteWindowIsKeptOnASlowHost(t *testing.T) {
	const pause = 300 * time.Millisecond
	for name, from := range map[string]time.Duration{"every try": 0, "the window's last 300 ms": time.Second - pause} {
		t.Run(name, func(t *testing.T) {
			var first time.Time
			slow := func(actx *tr.ActionContext, _ context.CancelFunc) error {
				if first.IsZero() {
					first = nowFn()
				}
				if nowFn().Sub(first) >= from {
					time.Sleep(pause)
				}
				return readyObs(actx, "true")
			}
			r := coverageAwaitStepped(t, []func(*tr.ActionContext, context.CancelFunc) error{slow}, nil, probeStep)
			if r.out["value"] != tr.OutcomeUnknown || r.rec["coverage"] != "complete" || r.rec["termination"] != "elapsed" ||
				r.rec["tries"] != float64(3) || r.rec["readable"] != float64(3) || r.rec["late_tries"] != float64(0) || !strings.Contains(fmt.Sprint(r.rec["why"]), "stayed true for 1s") {
				t.Fatalf("slow host: %v coverage %v termination %v tries %v late %v why %v", r.out, r.rec["coverage"], r.rec["termination"], r.rec["tries"], r.rec["late_tries"], r.rec["why"])
			}
		})
	}
}

// Red control: one readable true, then the step's context cancelled
// during its pause. Not "stayed true for 1s": coverage partial,
// termination cancelled, the why says what was covered; the table says
// kept (n/m readable), never kept.
func TestAwaitCoverageCancelledAfterOneReadIsNotAWholeWindow(t *testing.T) {
	first := func(actx *tr.ActionContext, cancel context.CancelFunc) error {
		err := readyObs(actx, "true")
		cancel()
		return err
	}
	r := coverageAwait(t, []func(*tr.ActionContext, context.CancelFunc) error{first}, map[string]string{"within_seconds": "60"})
	why := fmt.Sprint(r.rec["why"])
	if r.out["value"] != tr.OutcomeUnknown || r.rec["coverage"] != "partial" || r.rec["termination"] != "cancelled" ||
		strings.Contains(why, "stayed") || !strings.Contains(why, "sampled only") {
		t.Fatalf("cancelled: %v coverage %v termination %v why %q", r.out, r.rec["coverage"], r.rec["termination"], why)
	}
	if row := tableRow(t, r.hist); row["readiness"] != "kept (1/1 readable)" {
		t.Fatalf("table: %v", row)
	}
}

// Red control: readable and unreadable tries mixed over the window (one in
// three unreadable): coverage partial, the unreadable counted, never
// "stayed"; the table says kept (n/m readable), never kept.
func TestAwaitCoverageMixedReadableAndUnreadableIsSampledOnly(t *testing.T) {
	r := coverageAwait(t, []func(*tr.ActionContext, context.CancelFunc) error{tryOf("true"), tryOf("unreadable"), tryOf("true"), tryOf("unreadable"), tryOf("true")}, nil)
	why := fmt.Sprint(r.rec["why"])
	if r.out["value"] != tr.OutcomeUnknown || r.rec["coverage"] != "partial" || r.rec["unreadable"] == float64(0) || strings.Contains(why, "stayed") {
		t.Fatalf("mixed: %v coverage %v unreadable %v why %q", r.out, r.rec["coverage"], r.rec["unreadable"], why)
	}
	if row := tableRow(t, r.hist); !strings.HasPrefix(fmt.Sprint(row["readiness"]), "kept (") || !strings.HasSuffix(fmt.Sprint(row["readiness"]), " readable)") {
		t.Fatalf("table: %v", row)
	}
}

// The return's complete-window twin: after the move every return poll is
// readable and false for the whole return window: "did not come back",
// coverage complete; the table: not back within the window. On the
// probe's clock, like its twin (#437): three return polls, all read, none
// cut at the bound.
func TestAwaitBackCoverageCompleteWindowIsNotBack(t *testing.T) {
	r := coverageAwaitStepped(t, []func(*tr.ActionContext, context.CancelFunc) error{tryOf("false")}, map[string]string{"back": "true", "back_within_seconds": "1"}, probeStep)
	b, _ := r.rec["back"].(map[string]any)
	if r.out["back"] != tr.OutcomeUnknown || b["coverage"] != "complete" || !strings.Contains(fmt.Sprint(b["why"]), "did not come back") {
		t.Fatalf("back complete: %v %v", r.out, b)
	}
	if b["tries"] != float64(3) || b["readable"] != float64(3) || b["late_tries"] != float64(0) || b["not_dispatched"] == nil {
		t.Fatalf("back complete: tries %v readable %v late %v not_dispatched %v, want 3, 3, 0, set", b["tries"], b["readable"], b["late_tries"], b["not_dispatched"])
	}
	if row := tableRow(t, r.hist); row["back"] != "no within 1 s" {
		t.Fatalf("table: %v", row)
	}
}

// Red controls of the return: a return wait cancelled at its first poll,
// and one whose polls were all unreadable, are unknown, not "did not come
// back within W"; the table says unknown with the coverage, never "no
// within".
func TestAwaitBackCoveragePartialIsUnknown(t *testing.T) {
	cancelled := func(actx *tr.ActionContext, cancel context.CancelFunc) error {
		err := readyObs(actx, "false")
		cancel()
		return err
	}
	moveThen := func(next func(*tr.ActionContext, context.CancelFunc) error) []func(*tr.ActionContext, context.CancelFunc) error {
		return []func(*tr.ActionContext, context.CancelFunc) error{tryOf("false"), next}
	}
	for name, tries := range map[string][]func(*tr.ActionContext, context.CancelFunc) error{
		"interrupted":    moveThen(cancelled),
		"all unreadable": moveThen(tryOf("unreadable")),
	} {
		t.Run(name, func(t *testing.T) {
			r := coverageAwait(t, tries, map[string]string{"back": "true", "back_within_seconds": "1"})
			b, _ := r.rec["back"].(map[string]any)
			why := fmt.Sprint(b["why"])
			if r.out["value"] != tr.OutcomeOK || r.out["back"] != tr.OutcomeUnknown || b["coverage"] == "complete" || strings.Contains(why, "did not come back") {
				t.Fatalf("%s: %v back %v", name, r.out, b)
			}
			if row := tableRow(t, r.hist); strings.HasPrefix(fmt.Sprint(row["back"]), "no within") || !strings.HasPrefix(fmt.Sprint(row["back"]), "unknown") {
				t.Fatalf("table: %v", row["back"])
			}
		})
	}
}
