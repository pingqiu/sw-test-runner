package v3block

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// --- (1) the one UNKNOWN window the run accepts ---

func acceptSum(verdicts map[string]string, failed int, gaps ...float64) *sdSummary {
	return &sdSummary{Verdicts: verdicts, Failed: failed, W4Gaps: gaps}
}

func TestSnapattachAcceptParam(t *testing.T) {
	// any one real window may be named; only a window that records gaps (4)
	// can ever be accepted (TestSnapattachAcceptUnknownOnlyTheNamedOutcome)
	for raw, ok := range map[string]bool{"": true, "4": true, "1": true, "2-3": true, "after-record": true, "5": false, "4,1": false, "ambiguous": false, " 4": false} {
		if _, err := acceptParam(raw); (err == nil) != ok {
			t.Errorf("accept_unknown %q: err %v, want ok=%v", raw, err, ok)
		}
	}
}

func TestSnapattachAcceptUnknownOnlyTheNamedOutcome(t *testing.T) {
	req := []string{"1", "2-3", "4", "after-record"}
	good := map[string]string{"1": "PASS", "2-3": "PASS", "4": "UNKNOWN", "after-record": "PASS"}
	ok, text := acceptUnknown(acceptSum(good, 0, 0.1, 0.3), "4", req)
	if !ok || !strings.Contains(text, "accepted by accept_unknown") || !strings.Contains(text, "0.1") || !strings.Contains(text, "UNKNOWN") {
		t.Errorf("the ruled outcome: %v %q; want accepted, UNKNOWN kept, gaps named", ok, text)
	}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range good {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for name, c := range map[string]struct {
		sum *sdSummary
		w   string
	}{
		"strict (no window named)":    {acceptSum(good, 0, 0.1), ""},
		"no gap recorded":             {acceptSum(good, 0), "4"},
		"a trial failed":              {acceptSum(good, 1, 0.1), "4"},
		"another window UNKNOWN":      {acceptSum(with("2-3", "UNKNOWN"), 0, 0.1), "4"},
		"another window FAIL":         {acceptSum(with("after-record", "FAIL"), 0, 0.1), "4"},
		"window 4 FAIL, not UNKNOWN":  {acceptSum(with("4", "FAIL"), 0, 0.1), "4"},
		"window 1 not judged at all":  {acceptSum(map[string]string{"2-3": "PASS", "4": "UNKNOWN", "after-record": "PASS"}, 0, 0.1), "4"},
		"a second window named":       {acceptSum(with("1", "UNKNOWN"), 0, 0.1), "4"},
		"a window with no gaps named": {acceptSum(with("2-3", "UNKNOWN"), 0, 0.1), "2-3"},
	} {
		if ok, text := acceptUnknown(c.sum, c.w, req); ok {
			t.Errorf("%s: accepted (%q)", name, text)
		}
	}
}

func TestSnapattachAcceptedSummaryKeepsUnknown(t *testing.T) {
	sum := &sdSummary{Real: map[string]int{"1": 5, "2-3": 5, "after-record": 5}, RealFails: map[string]int{}, W4Gaps: []float64{0.2}}
	err := summarize(sum, 5, []string{"1", "2-3", "4", "after-record"})
	if err == nil {
		t.Fatal("4 had no trial: summarize must still fail")
	}
	ok, text := acceptUnknown(sum, "4", sum.Required)
	if !ok || sum.Verdicts["4"] != "UNKNOWN" {
		t.Errorf("accepted %v (%q), verdict %q; want accepted with the verdict still UNKNOWN", ok, text, sum.Verdicts["4"])
	}
}

// --- (4) a cleaning (e) asked for needs its marker ---

func TestSnapattachECleanCensusWithoutMarkerIsNotOK(t *testing.T) {
	shortClean(t, 300*time.Millisecond)
	h := &cleanHead{}
	n := h.node()
	// the census is clean at once and the holder never reports a pass
	n.routes = append([]route{
		{"blockvolume: maintenance volume=", func(string) (string, int) { return "", 1 }},
		{"python3 -I -c", func(string) (string, int) { return "s0sha\n", 0 }},
	}, n.routes...)
	r := headroomRun(n)
	r.v.LayoutID, r.v.Log = "0a1b2c3d0a1b2c3d0a1b2c3d0a1b2c3d", "/w/vol/a-v1.1.log"
	e, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true)
	if err != nil {
		t.Fatal(err)
	}
	if e.OK || e.Cleaned {
		t.Errorf("e = %+v; a clean census with no cleaning seen is not OK when (e) asked for a cleaning", e)
	}
	// a census-only call needs no marker
	e, err = r.checkE(map[string]bool{"s0sha": true}, "", false)
	if err != nil || !e.OK {
		t.Errorf("census only: %+v %v; want OK without a cleaning", e, err)
	}
}

// --- (2) the memory row reads its attachment back ---

func TestSnapattachP8ReadbackHashesTheAttachment(t *testing.T) {
	const want = "sum-p8-mem-01"
	for name, c := range map[string]struct {
		body, status, rec string
		ok                bool
	}{
		"equal":                      {want, "200", want, true},
		"other bytes, record agrees": {"sum-else", "200", want, false},
		"bytes agree, other record":  {want, "200", "sum-else", false},
		"same bytes, not 200":        {want, "500", want, false},
		"absent":                     {"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "404", "", false},
	} {
		head := &fakeHead{live: map[string]bool{"s0": true}}
		saved := sdAttached
		sdAttached = func(r *sdRun, nm string, mem int64, guest, await, watchAtt bool) (sdAnswer, sdTimes, error) {
			head.live[nm] = true
			r.st.Att[nm] = "sum-" + nm
			return sdAnswer{State: "succeeded"}, sdTimes{Answer: 3 * time.Millisecond}, nil
		}
		get := 0
		n := &routeNode{routes: append([]route{{"/chunk/snapshot/attachment?volumeID=", func(string) (string, int) {
			get++
			return fmt.Sprintf("%s\n0\n%s\n%s\n", c.body, c.status, c.rec), 0
		}}}, head.routes()...)}
		r := headroomRun(n)
		r.st.LBAs, r.st.MemBytes, r.st.Work = 16, 1<<20, "/w/sd"
		r.s.SizeBytes = 1 << 30
		actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		act := tr.Action{Action: "v3_vs_snapattach", Params: map[string]string{"mode": "p8", "cell": "mem", "log_bytes": "0", "count": "1", "readback": "true"}}
		_, err := r.p8(actx, act)
		sdAttached = saved
		if get != 1 {
			t.Errorf("%s: %d attachment reads, want 1", name, get)
		}
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok=%v", name, err, c.ok)
		}
		row := ""
		for _, cmd := range n.cmds {
			if strings.Contains(cmd, "p8.jsonl") {
				row = cmd
			}
		}
		if c.ok && !strings.Contains(row, `"readback":"ok"`) {
			t.Errorf("%s: the row does not record the readback: %s", name, row)
		}
	}
	// without readback, no read
	head := &fakeHead{live: map[string]bool{"s0": true}}
	saved := sdAttached
	defer func() { sdAttached = saved }()
	sdAttached = func(r *sdRun, nm string, mem int64, guest, await, watchAtt bool) (sdAnswer, sdTimes, error) {
		head.live[nm] = true
		r.st.Att[nm] = "sum-" + nm
		return sdAnswer{State: "succeeded"}, sdTimes{}, nil
	}
	n := &routeNode{routes: head.routes()}
	r := headroomRun(n)
	r.st.LBAs, r.st.MemBytes, r.st.Work = 16, 1<<20, "/w/sd"
	r.s.SizeBytes = 1 << 30
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := r.p8(actx, tr.Action{Params: map[string]string{"mode": "p8", "cell": "log0", "log_bytes": "0", "count": "1"}}); err != nil {
		t.Fatal(err)
	}
	if indexOf(n.cmds, "/chunk/snapshot/attachment?volumeID=") >= 0 {
		t.Error("a cell without readback read its attachment")
	}
}

// --- the delete waits out 409 layout_busy only ---

func busyDelete(answers ...string) *routeNode {
	i := 0
	return &routeNode{routes: []route{{"/chunk/snapshot/delete", func(string) (string, int) {
		a := answers[len(answers)-1]
		if i < len(answers) {
			a = answers[i]
		}
		i++
		return a, 0
	}}}}
}

const (
	busy409    = `{"code":"layout_busy","message":"layout busy","retryable":true}` + "\n409 0.001"
	refused409 = `{"code":"layout_refused","message":"has dependents","retryable":false}` + "\n409 0.001"
	deleted200 = `{"volumeID":"v1","name":"s1","state":"deleted"}` + "\n200 0.001"
)

func TestSnapattachDeleteWaitsOutLayoutBusy(t *testing.T) {
	b := sdDeleteBusyBound
	sdDeleteBusyBound = 3 * time.Second
	defer func() { sdDeleteBusyBound = b }()

	n := busyDelete(busy409, busy409, deleted200)
	r := headroomRun(n)
	if err := r.deleteSnapshot("s1"); err != nil {
		t.Fatalf("busy, busy, deleted: %v", err)
	}
	if len(n.cmds) != 3 || r.st.DeleteBusyWaits != 1 || r.st.DeleteBusyMaxMs <= 0 {
		t.Errorf("%d deletes, waits %d, max %.0f ms; want 3 deletes, one wait counted with its time", len(n.cmds), r.st.DeleteBusyWaits, r.st.DeleteBusyMaxMs)
	}
	for name, ans := range map[string][]string{
		"refused (other 409)": {refused409, deleted200},
		"busy, not retryable": {`{"code":"layout_busy","retryable":false}` + "\n409 0.001", deleted200},
		"503 busy-looking":    {`{"code":"layout_busy","retryable":true}` + "\n503 0.001", deleted200},
	} {
		n := busyDelete(ans...)
		r := headroomRun(n)
		if err := r.deleteSnapshot("s1"); err == nil || len(n.cmds) != 1 || r.st.DeleteBusyWaits != 0 {
			t.Errorf("%s: err %v after %d deletes, waits %d; want a failure on the first answer", name, err, len(n.cmds), r.st.DeleteBusyWaits)
		}
	}
	sdDeleteBusyBound = 300 * time.Millisecond
	n = busyDelete(busy409)
	r = headroomRun(n)
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- r.deleteSnapshot("s1") }()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("busy throughout: the delete never gave up (no bound)")
	}
	if err == nil || !strings.Contains(err.Error(), "layout_busy") {
		t.Errorf("busy throughout: %v, want an error naming layout_busy", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("busy throughout took %s, past the bound", took)
	}
}

// --- P10's finish: the accepted window stays UNKNOWN; every wait reported ---

func TestSnapattachP10FinishKeepsTheAcceptedWindowUnknown(t *testing.T) {
	n := &routeNode{}
	r := headroomRun(n)
	r.st.Work = "/w/sd"
	r.st.LeaseWaits, r.st.LeaseWaitMaxMs = 2, 900
	r.st.DeleteBusyWaits, r.st.DeleteBusyMaxMs = 3, 1500
	var lines []string
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	sum := &sdSummary{Trials: 15, Real: map[string]int{"1": 5, "2-3": 5, "after-record": 5}, RealFails: map[string]int{}, W4Gaps: []float64{0.1, 0.3}}
	out, err := r.p10Finish(actx, sum, 5, []string{"1", "2-3", "4", "after-record"}, "4", nil)
	if err != nil {
		t.Fatalf("the ruled outcome failed: %v", err)
	}
	if sum.Verdicts["4"] != "UNKNOWN" || out["accepted_unknown"] != "4" {
		t.Errorf("verdict %q, output %q; want 4 still UNKNOWN and the output naming it", sum.Verdicts["4"], out["accepted_unknown"])
	}
	row := ""
	for _, c := range n.cmds {
		if strings.Contains(c, "p10-summary") {
			row = c
		}
	}
	if !strings.Contains(row, `"4":"UNKNOWN"`) || !strings.Contains(row, `"accepted_unknown":"window 4 UNKNOWN accepted`) || strings.Contains(row, `"4":"PASS"`) {
		t.Errorf("the summary row does not keep 4 UNKNOWN with its acceptance: %s", row)
	}
	if !strings.Contains(row, `"delete_busy_waits":3`) || !strings.Contains(row, `"delete_busy_max_ms":1500`) {
		t.Errorf("the summary row does not carry the delete waits: %s", row)
	}
	all := strings.Join(lines, "\n")
	if !strings.Contains(all, "lease waits 2, max 900 ms; delete busy waits 3, max 1500 ms") {
		t.Errorf("the summary line does not give the delete waits beside the lease waits: %q", all)
	}
	// strict: the same summary fails, and nothing says accepted
	n2 := &routeNode{}
	r2 := headroomRun(n2)
	r2.st.Work = "/w/sd"
	sum2 := &sdSummary{Trials: 15, Real: map[string]int{"1": 5, "2-3": 5, "after-record": 5}, RealFails: map[string]int{}, W4Gaps: []float64{0.1}}
	out2, err := r2.p10Finish(actx, sum2, 5, []string{"1", "2-3", "4", "after-record"}, "", nil)
	if err == nil || out2["accepted_unknown"] != "" || sum2.Accepted != "" {
		t.Errorf("strict: err %v, output %q; want the failure as before", err, out2["accepted_unknown"])
	}
}
