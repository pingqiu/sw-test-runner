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
		randomrun.HeaderGapHook = func() {
			if gap {
				writeSample(actx.History, fullStore())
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
