package v3block

// Review round 2 of the soak's capacity budgets: the store-capacity cause
// is learnt and kept at every boundary of the run (the fault events'
// healthy points, the end of a fault run, the coverage tail), only from
// records after the run's own header, and the preflight knows a symlinked
// path by the filesystem df reports for it.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

func fullStore() map[string]any {
	return map[string]any{"kind": "store", "state": "active", "max_volumes": 64, "free_volumes": 0, "writable_volumes": 0,
		"used_bytes": 1, "disk_free_bytes": 200 * gib, "weed_master": testStoreMaster, "store_dir": testStoreDir}
}

func writeSample(h *tr.History, smp map[string]any) {
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "resource_sample", Result: smp})
}

// drawnSoFar counts the drawn operations a history holds (gen_step records
// not forced).
func drawnSoFar(t *testing.T, p string) int {
	t.Helper()
	n := 0
	for _, r := range records(t, p) {
		if r.Verb == "gen_step" && r.Result["forced"] == nil {
			n++
		}
	}
	return n
}

// stopRecorded says the history records the run's stop with the store's
// capacity as its reason (gen_stop).
func stopRecorded(recs []tr.HistoryRecord) bool {
	for _, r := range recs {
		if r.Verb == "gen_stop" && strings.HasPrefix(fmt.Sprint(r.Result["why"]), "store capacity") {
			return true
		}
	}
	return false
}

// A capacity sample learnt during a fault event's or a resolution's
// healthy check (the sample written in the healthy callback itself, the
// healthy point then false and every later one too) is the run's cause:
// not "unhealthy"; no operation after it, and no fault event after the one
// in progress. Each variant writes it in
// another healthy call, so both boundaries (after a step's unknowns, and
// after a fault event) are reached.
func TestCapacityLearntInAFaultHealthyCheckIsTheCause(t *testing.T) {
	boundaries := map[string]bool{}
	for k := 1; k <= 6; k++ {
		t.Run("healthy call "+strconv.Itoa(k), func(t *testing.T) {
			f := &faultFake{}
			f.install(t)
			actx, p := genRunCtx(t)
			act := faultAct("300", "0.5")
			act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
			calls := 0
			inner := genHandlers["v3_op_healthy"]
			genHandlers["v3_op_healthy"] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
				calls++
				if calls == k {
					recs := records(t, a.History.Path())
					last := recs[len(recs)-1]
					boundaries[last.Verb] = true
					writeSample(a.History, fullStore())
					f.unhealthy, f.healthyCall = 1<<30, 0 // this healthy point and every later one false
				}
				return inner(ctx, a, x)
			}
			if _, err := v3GenRun(context.Background(), actx, act); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			if calls < k {
				t.Skipf("only %d healthy calls", calls)
			}
			recs := records(t, p)
			if cov := lastCoverage(t, recs).Result; cov["ended"] != "store capacity" {
				t.Fatalf("ended %v, want store capacity", cov["ended"])
			}
			if steps, _ := afterSample(recs); len(steps) != 0 {
				t.Fatalf("operations dispatched after the reason was learnt: %v", steps)
			}
			// The fault event whose healthy check brought the sample may
			// complete (its kill after its look); no later event starts.
			if evs := faultEventsAfterSample(recs); len(evs) > 1 {
				t.Fatalf("fault events after the reason was learnt, after operations %v", evs)
			}
		})
	}
	t.Logf("records before the healthy calls the sample was written in: %v", boundaries)
}

// faultEventsAfterSample are the after_op values of the fault events
// recorded after the first store sample, each once.
func faultEventsAfterSample(recs []tr.HistoryRecord) []string {
	seen, out := false, []string{}
	for _, r := range recs {
		if r.Verb == "resource_sample" {
			seen = true
			continue
		}
		if seen && (r.Verb == "fault_kill" || r.Verb == "master_outage" || r.Verb == "fault_during") {
			if a := fmt.Sprint(r.Result["after_op"]); len(out) == 0 || out[len(out)-1] != a {
				out = append(out, a)
			}
		}
	}
	return out
}

// A capacity sample learnt at the end of a fault run (the restart and the
// final healthy point after the last operation) ends the run "store
// capacity" with its gen_stop, and no coverage-tail operation follows it.
func TestCapacityLearntInTheFaultRunsEndIsTheCause(t *testing.T) {
	f := &faultFake{}
	f.install(t)
	actx, p := genRunCtx(t)
	act := faultAct("40", "0.3")
	act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
	written := false
	for _, name := range []string{"v3_op_healthy", "v3_op_restart"} {
		inner := genHandlers[name]
		genHandlers[name] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
			if !written && drawnSoFar(t, a.History.Path()) >= 40 {
				written = true
				writeSample(a.History, fullStore())
			}
			return inner(ctx, a, x)
		}
	}
	if _, err := v3GenRun(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	if !written {
		t.Fatal("no healthy point or restart after the last operation")
	}
	recs := records(t, p)
	if cov := lastCoverage(t, recs).Result; cov["ended"] != "store capacity" || !stopRecorded(recs) {
		t.Fatalf("ended %v, gen_stop recorded %v; want store capacity, recorded", cov["ended"], stopRecorded(recs))
	}
	if steps, _ := afterSample(recs); len(steps) != 0 {
		t.Fatalf("tail operations after the reason was learnt: %v", steps)
	}
}

// A capacity sample learnt in the first coverage-tail operation stops the
// tail: the next tail operation (the sentinel) is not dispatched, and the
// run ends "store capacity" with its gen_stop.
func TestCapacityLearntInTheTailStopsIt(t *testing.T) {
	f := &fakeProduct{}
	f.install(t)
	actx, p := genRunCtx(t)
	act := genAct("300")
	act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
	written := false
	for name, inner := range genHandlers {
		name, inner := name, inner
		genHandlers[name] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
			if st := lastStep(t, a.History.Path()); !written && name != "v3_op_observe" && st != nil && st["forced"] == "tail" {
				written = true
				writeSample(a.History, fullStore())
			}
			return inner(ctx, a, x)
		}
	}
	if _, err := v3GenRun(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	if !written {
		t.Fatal("no tail operation to write the sample in")
	}
	recs := records(t, p)
	if steps, _ := afterSample(recs); len(steps) != 0 {
		t.Fatalf("the tail went on after the reason was learnt: %v", steps)
	}
	if cov := lastCoverage(t, recs).Result; cov["ended"] != "store capacity" || !stopRecorded(recs) {
		t.Fatalf("ended %v, gen_stop recorded %v; want store capacity, recorded", cov["ended"], stopRecorded(recs))
	}
}

// A record another writer appends between the run's start and its header
// (a full sample of the run's own store) is not this run's: the run goes
// to its budget. Its twin, the same sample just after the header, stops it.
func TestCapacityFeedStartsAtTheRunsOwnHeader(t *testing.T) {
	for _, gap := range []bool{true, false} {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("200")
		act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
		randomrun.HeaderGapHook = func(h *tr.History) {
			if gap {
				writeSample(h, fullStore())
			}
		}
		written := false
		inner := genHandlers["v3_op_create"]
		genHandlers["v3_op_create"] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
			if !gap && !written {
				written = true
				writeSample(a.History, fullStore())
			}
			return inner(ctx, a, x)
		}
		_, err := v3GenRun(context.Background(), actx, act)
		randomrun.HeaderGapHook = nil
		if err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		want := "store capacity"
		if gap {
			want = "ops"
		}
		if cov := lastCoverage(t, records(t, p)).Result; cov["ended"] != want {
			t.Errorf("a full sample %s the header: ended %v, want %s", map[bool]string{true: "before", false: "after"}[gap], cov["ended"], want)
		}
	}
}

// The preflight knows a path by the filesystem df reports for it: a
// symlink's target (stat -L), not the filesystem the link itself lives on.
func TestCapacityPreflightFollowsSymlinks(t *testing.T) {
	t.Run("same target, budgets together", func(t *testing.T) {
		n, a := capHost(), capAct()
		// The work directory is a link on / to the store's data disk, 450 GiB
		// free: the store's and the work directory's budgets together (460.4
		// GiB) do not fit.
		n.free["/w/weed/v"] = [2]string{"/dev/sdb1", strconv.FormatInt(450*gib, 10)}
		n.free["/w"] = [2]string{"/dev/sdb1", strconv.FormatInt(450*gib, 10)}
		n.dev = map[string]string{"/w/weed/v": "2065", "/w": "2065", "/r": "2049"}
		n.linkDev = map[string]string{"/w": "2049"}
		if _, err := runPreflight(t, n, a); err == nil || !strings.Contains(err.Error(), "disk") {
			t.Fatalf("err %v, want a refusal naming the disk", err)
		}
	})
	t.Run("different target, budgets apart", func(t *testing.T) {
		n, a := capHost(), capAct()
		// The work directory is a link on the store's disk to another
		// filesystem with 10 GiB free: its own budget (27.9 GiB) does not fit.
		n.free["/w"] = [2]string{"/dev/sdc1", strconv.FormatInt(10*gib, 10)}
		n.dev = map[string]string{"/w/weed/v": "2065", "/w": "2081", "/r": "2049"}
		n.linkDev = map[string]string{"/w": "2065"}
		if _, err := runPreflight(t, n, a); err == nil || !strings.Contains(err.Error(), "disk") {
			t.Fatalf("err %v, want a refusal naming the disk", err)
		}
	})
	t.Run("a link to the store's own disk, room for both", func(t *testing.T) {
		n, a := capHost(), capAct()
		n.dev = map[string]string{"/w/weed/v": "2065", "/w": "2065", "/r": "2049"}
		n.linkDev = map[string]string{"/w": "2049"}
		if _, err := runPreflight(t, n, a); err != nil {
			t.Fatalf("a link whose target shares the store's disk with room: %v", err)
		}
	})
}
