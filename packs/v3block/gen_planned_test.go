package v3block

// A planned duration (v3_gen_run gen_seconds, as v3_op_session's
// plan_seconds): no new operation is proposed once gen_seconds have passed
// since the generator's start; the operation in progress finishes, the
// tail and the sweep run as at any end, and the run ends ok, "planned
// duration" in gen_coverage. The proposals up to the stop are exactly the
// seed's: the check draws nothing.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// stepLines are a history's gen_step records before its coverage tail and
// sweep, as pin lines.
func stepLines(t *testing.T, p string) []string {
	t.Helper()
	var out []string
	for _, l := range strings.Split(pinLines(t, p), "\n") {
		if strings.Contains(l, " gen_step ") && !strings.Contains(l, `"forced":"tail"`) {
			out = append(out, l)
		}
	}
	return out
}

func TestGenRunStopsAtItsPlannedDuration(t *testing.T) {
	// A clock that advances one second each time it is read.
	clock := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	defer func(n func() time.Time) { genNow = n }(genNow)
	genNow = func() time.Time { clock = clock.Add(time.Second); return clock }
	run := func(seconds string) (string, map[string]any) {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("2000")
		act.Params["pool"] = strings.Join(pool(32), " ")
		act.Params["spares"] = strings.Join(spareNames(300), " ")
		act.Params["gen_seconds"] = seconds
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		return p, lastCoverage(t, records(t, p)).Result
	}
	full, fc := run("")
	if fc["ended"] != "ops" || fc["drawn"] != float64(2000) {
		t.Fatalf("without gen_seconds: ended %v after %v drawn, want ops after 2000", fc["ended"], fc["drawn"])
	}
	planned, pc := run("300")
	if pc["ended"] != "planned duration" || pc["gen_seconds"] != float64(300) {
		t.Fatalf("gen_seconds 300: ended %v, gen_seconds %v; want planned duration, 300", pc["ended"], pc["gen_seconds"])
	}
	drawn, _ := pc["drawn"].(float64)
	if drawn <= 0 || drawn >= 2000 {
		t.Fatalf("gen_seconds 300: %v drawn", pc["drawn"])
	}
	fs, ps := stepLines(t, full), stepLines(t, planned)
	if len(ps) == 0 || len(ps) >= len(fs) {
		t.Fatalf("%d steps planned, %d in the full run", len(ps), len(fs))
	}
	for i := range ps {
		if ps[i] != fs[i] {
			t.Fatalf("step %d differs from the seed's run:\nfull    %s\nplanned %s", i+1, fs[i], ps[i])
		}
	}
	// A bad gen_seconds is refused before any operation.
	for _, bad := range []string{"-1", "x", "1.5"} {
		f := &fakeProduct{}
		f.install(t)
		actx, _ := genRunCtx(t)
		act := genAct("20")
		act.Params["gen_seconds"] = bad
		if _, err := v3GenRun(context.Background(), actx, act); err == nil || len(f.calls) != 0 {
			t.Errorf("gen_seconds %q: err %v, %d operations", bad, err, len(f.calls))
		}
	}
}
