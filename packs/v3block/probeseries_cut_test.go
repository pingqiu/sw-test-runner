package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// judgeC0 is C0 as the checker (checkers/history_check.py) judges a history
// file: its verdict and findings.
func judgeC0(t *testing.T, history string) (string, []any) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checker cannot judge the fake run")
		}
	}
	out := filepath.Join(filepath.Dir(history), "c0.json")
	end, err := checkerEnd(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", "C0")
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", b)
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("checker: %v\n%s", err, b)
		}
	}
	if b, err = os.ReadFile(out); err != nil {
		t.Fatal(err)
	}
	var all map[string]struct {
		Verdict  string `json:"verdict"`
		Findings []any  `json:"findings"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	return all["C0"].Verdict, all["C0"].Findings
}

// Around host 0's cut (the failover cell): a probe of the cut volume v1 is
// issued as usual before the cut proven + the serving bound - one renewal
// interval; none inside that band (control d); from the bound until the heal
// is invoked each carries expect not_ok and host host0, and the real C0
// takes the fenced holder's no-answers as declared (control a, end to end);
// after the heal, as usual. The bystander tgt is never declared. The fake
// holder answers nothing from the bound until the heal; the heal is invoked
// after v1's third operation answered so (by the fake, declared or not).
func TestProbeSeriesDeclaresPastTheFenceAndWaitsOutTheBand(t *testing.T) {
	f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
	actx, path := probeCtx(t, f)
	h := actx.History
	bound := time.Duration(probeFence.boundSeconds * float64(probeSecond))
	band := time.Duration(probeFence.bandSeconds * float64(probeSecond))
	var mu sync.Mutex
	fencedFrom, healed, fencedN := int64(-1), false, 0
	f.answer = func(vol string) string {
		mu.Lock()
		defer mu.Unlock()
		if vol == "v1" && fencedFrom >= 0 && !healed && h.Now() >= fencedFrom {
			fencedN++
			return tr.OutcomeUnknown
		}
		return tr.OutcomeOK
	}
	f.after = func(_ *tr.ActionContext, _ string, params map[string]string) {
		mu.Lock()
		heal := params["volume"] == "v1" && fencedN >= 3 && !healed
		mu.Unlock()
		if !heal {
			return
		}
		seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.NetUncut", Verb: "fault_restore", Args: map[string]any{"fault_key": "net_cut:host0", "probe_ports": "20004"}})
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		healed = true
		mu.Unlock()
		if err := h.Complete(seq, tr.OutcomeOK, map[string]any{"probe": "open"}); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := v3ProbeSeries(ctx, actx, tr.Action{Params: probeParams(nil)})
		done <- err
	}()
	waitFor(t, "probes before the cut", func() bool { return f.minWrites("v1", "tgt") >= 2 })
	seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.NetCut", Verb: "fault_apply",
		Args: map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1", "probe_ports": "20004"}})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	fencedFrom = h.Now() + int64(bound)
	mu.Unlock()
	if err := h.Complete(seq, tr.OutcomeOK, map[string]any{"probe": "timeout"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the heal", func() bool { mu.Lock(); defer mu.Unlock(); return healed })
	at := f.minWrites("v1")
	waitFor(t, "probes after the heal", func() bool { return f.minWrites("v1") >= at+2 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the series did not end with its context")
	}
	_ = h.Close()

	recs := historyRecords(t, path)
	var proven int64 = -1
	var healSeq uint64
	for _, r := range recs {
		if r.Kind == tr.HistoryComplete && r.Of == seq {
			proven = r.MonoNs
		}
		if r.Kind == tr.HistoryInvoke && r.Verb == "fault_restore" {
			healSeq = r.Seq
		}
	}
	if proven < 0 || healSeq == 0 {
		t.Fatalf("no cut proof or heal in the history")
	}
	declaredWrites := 0
	for _, r := range recs {
		if r.Kind != tr.HistoryInvoke || r.Args["probe"] != true {
			continue
		}
		since := time.Duration(r.MonoNs - proven)
		inCut := r.Volume == "v1" && since >= 0 && r.Seq < healSeq
		if inCut && since >= bound-band && since < bound {
			t.Errorf("control d: %s %s seq %d issued %v after the cut's proof, inside the band [%v, %v)", r.Verb, r.Volume, r.Seq, since, bound-band, bound)
		}
		want := inCut && since >= bound
		if got := r.Args["expect"] == "not_ok"; got != want {
			t.Errorf("%s %s seq %d at %v after the proof: declared %v, want %v", r.Verb, r.Volume, r.Seq, since, got, want)
		}
		if want && r.Args["host"] != "host0" {
			t.Errorf("%s %s seq %d declared on host %v", r.Verb, r.Volume, r.Seq, r.Args["host"])
		}
		if want && r.Verb == "write" {
			declaredWrites++
		}
	}
	if declaredWrites == 0 {
		t.Error("no declared probe write past the bound: FENCE would not be exercised")
	}
	for _, r := range recs {
		if r.Verb == "probe_series_end" {
			w, _ := r.Result["fence_band_waits"].(map[string]any)
			d, _ := r.Result["declared_not_ok"].(map[string]any)
			if w["v1"] == nil || d["v1"] == nil || w["tgt"] != nil || d["tgt"] != nil {
				t.Errorf("end record: band waits %v, declared %v", w, d)
			}
		}
	}
	if v, findings := judgeC0(t, path); v != "PASS" {
		t.Errorf("control a: C0 %s: %v", v, findings)
	}
}

// The plan alone, on the history's clock: before the band as usual; inside
// it a wait until the bound; from the bound declared; after the heal as
// usual; a volume outside the cut set, or a cut not proven ok, never.
func TestCutViewPlansFromTheProvenCut(t *testing.T) {
	actx, path := deadlineCtx(t, &fakeNode{})
	h := actx.History
	t.Cleanup(func() { _ = h.Close() })
	c, err := newCutView(path)
	if err != nil {
		t.Fatal(err)
	}
	bound, band := 20*time.Second, 8700*time.Millisecond
	op := func(verb, outcome string, args map[string]any) uint64 {
		t.Helper()
		seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.NetCut", Verb: verb, Args: args})
		if err == nil {
			err = h.Complete(seq, outcome, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	op("fault_apply", tr.OutcomeUnknown, map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1"})
	if p, _, _ := c.plan("v1", h.Now()+int64(bound), bound, band); p != probeAsUsual {
		t.Fatalf("a cut not proven ok: plan %v", p)
	}
	s := op("fault_apply", tr.OutcomeOK, map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1 v2"})
	var proven int64
	for _, r := range historyRecords(t, path) {
		if r.Kind == tr.HistoryComplete && r.Of == s {
			proven = r.MonoNs
		}
	}
	at := func(d time.Duration) int64 { return proven + int64(d) }
	for _, k := range []struct {
		vol  string
		at   time.Duration
		want probePlan
		wait time.Duration
	}{
		{"v1", 11 * time.Second, probeAsUsual, 0},
		{"v1", 11300 * time.Millisecond, probeWait, 8700 * time.Millisecond},
		{"v2", 19 * time.Second, probeWait, time.Second},
		{"v1", 20 * time.Second, probeNotOK, 0},
		{"v1", 50 * time.Second, probeNotOK, 0},
		{"v3", 25 * time.Second, probeAsUsual, 0},
	} {
		p, w, err := c.plan(k.vol, at(k.at), bound, band)
		if err != nil || p != k.want || w != k.wait {
			t.Errorf("%s at the proof + %v: plan %v wait %v (%v), want %v wait %v", k.vol, k.at, p, w, err, k.want, k.wait)
		}
	}
	op("fault_restore", tr.OutcomeOK, map[string]any{"fault_key": "net_cut:host0"})
	if p, _, _ := c.plan("v1", at(30*time.Second), bound, band); p != probeAsUsual {
		t.Errorf("after the heal: plan %v", p)
	}
}

// The fence facts come from checks.json net_cut, each cited: the serving
// bound 20 s and one renewal interval 8.7 s (20/3 + the 2 s renewal call).
func TestProbeFenceIsChecksJSONs(t *testing.T) {
	if !probeFenceOK || probeFence.boundSeconds != 20 || probeFence.bandSeconds != 8.7 {
		t.Fatalf("probe fence %+v ok %v", probeFence, probeFenceOK)
	}
	if _, ok := readProbeFence([]byte(`{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 8.7}}`)); ok {
		t.Error("an uncited renewal interval was accepted")
	}
	if _, ok := readProbeFence([]byte(`{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 20, "renewal_interval_cite": "y"}}`)); ok {
		t.Error("an interval as long as the bound was accepted")
	}
}
