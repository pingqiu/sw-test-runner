package v3block

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// A restore whose target is not released is a failed restore, and the
// failure names the release: a target left in place keeps its snapshot
// undeletable, and the run would only learn it trials later as a 409.
func TestSnapattachRestoreFailsWhenItsTargetIsNotReleased(t *testing.T) {
	saved := sdRestoreOn
	defer func() { sdRestoreOn = saved }()
	sdRestoreOn = func(r *sdRun, name, expect string, corrupt bool, tgt *vsVolume) (sdVerify, int, int, error) {
		return sdVerify{}, 4096, -1, nil // restored and verified
	}
	for state, ok := range map[string]bool{"deleted": true, "deleting": false} {
		n := &routeNode{routes: []route{{" ops chunk volume-delete ", func(string) (string, int) { return `{"volume":"vr001-0a","state":"` + state + `"}`, 0 }},
			{" ops chunk release ", func(string) (string, int) { return `{"state":"released"}`, 0 }}}}
		r := headroomRun(n)
		r.s.Spares = []vsVolume{{Name: "vr001", NQN: "nqn.test:vr001"}}
		_, _, _, err := r.restoreVerify("p10-001", "/w/expect.json", false)
		if ok && err != nil {
			t.Errorf("target %s: %v", state, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "release vr001")) {
			t.Errorf("target %s: restore verdict %v, want a failure naming the release", state, err)
		}
	}
}

// The holder of a restore's target is stopped before the target is deleted
// (the product deletes only a cleanly stopped volume).
func TestSnapattachReleaseStopsTheHolderFirst(t *testing.T) {
	signalled := false
	n := &routeNode{routes: []route{
		{"kill -TERM 4242", func(string) (string, int) { signalled = true; return "sent eA==", 0 }},
		{"/proc/4242", func(string) (string, int) {
			if signalled {
				return "absent", 0
			}
			return "start 99", 0
		}},
		{" ops chunk volume-delete ", func(string) (string, int) { return `{"volume":"vr001-0a","state":"deleted"}`, 0 }},
		{" ops chunk release ", func(string) (string, int) { return `{"state":"released"}`, 0 }},
	}}
	if err := headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001", PID: "4242", PIDStart: "99"}); err != nil {
		t.Fatal(err)
	}
	sig, del := -1, -1
	for i, c := range n.cmds {
		if strings.Contains(c, "kill -TERM 4242") && sig < 0 {
			sig = i
		}
		if strings.Contains(c, " ops chunk volume-delete ") {
			del = i
		}
	}
	if sig < 0 || del < 0 || sig > del {
		t.Errorf("holder signal at %d, volume-delete at %d: the holder must be stopped first", sig, del)
	}
}

// fakeHead is a HEAD's names behind the list and delete routes.
type fakeHead struct{ live map[string]bool }

func (h *fakeHead) names() []string {
	var out []string
	for n := range h.live {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (h *fakeHead) routes() []route {
	return []route{
		{"/chunk/snapshots?", func(cmd string) (string, int) { return listed(h.names()...)(cmd) }},
		{"/chunk/snapshot/delete", func(cmd string) (string, int) {
			m := regexp.MustCompile(`"name":"([^"]+)"`).FindStringSubmatch(cmd)
			if m == nil || !h.live[m[1]] {
				return `{"code":"not_found"}` + "\n404 0.001", 0
			}
			delete(h.live, m[1])
			return `{"volumeID":"v1","name":"` + m[1] + `","state":"deleted"}` + "\n200 0.001", 0
		}},
	}
}

// A P8 cell leaves HEAD holding the names it held before the cell, and each
// row records the wait for an idle HEAD before its snapshot; the cell's
// line gives the count of waits that were not zero and the longest.
func TestSnapattachP8CellLeavesHeadAsFound(t *testing.T) {
	head := &fakeHead{live: map[string]bool{"s0": true}}
	saved := sdAttached
	defer func() { sdAttached = saved }()
	idle := map[string]time.Duration{"p8-log0-02": 1500 * time.Millisecond}
	sdAttached = func(r *sdRun, name string, mem int64, guest, await, watchAtt bool) (sdAnswer, sdTimes, error) {
		head.live[name] = true
		r.st.Att[name] = "sum-" + name
		return sdAnswer{State: "succeeded"}, sdTimes{Answer: 3 * time.Millisecond, Idle: idle[name]}, nil
	}
	n := &routeNode{routes: head.routes()}
	r := headroomRun(n)
	r.st.LBAs, r.st.MemBytes, r.st.Work = 16, 1<<20, "/w/sd"
	r.s.SizeBytes = 1 << 30
	var lines []string
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	act := tr.Action{Action: "v3_vs_snapattach", Params: map[string]string{"mode": "p8", "cell": "log0", "log_bytes": "0", "count": "3"}}
	if _, err := r.p8(actx, act); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(head.names(), ","); got != "s0" {
		t.Errorf("HEAD after the cell holds %s, want s0 as before", got)
	}
	if _, left := r.st.Att["p8-log0-01"]; left {
		t.Error("a released name stays in the expected census")
	}
	var rows []string
	for _, c := range n.cmds {
		if strings.Contains(c, "p8.jsonl") {
			rows = append(rows, c)
		}
	}
	if len(rows) != 3 || !strings.Contains(rows[1], `"idle_ms":1500`) || !strings.Contains(rows[0], `"idle_ms":0`) {
		t.Errorf("rows do not record the idle wait: %q", rows)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "idle waits 1, max 1500 ms") {
		t.Errorf("the cell line does not give the waits: %q", lines)
	}
}

// headIdle reports how long it waited (zero when HEAD was idle at once), and
// a HEAD still busy at the bound is a product finding, not a harness fault.
func TestSnapattachIdleWaitIsMeasured(t *testing.T) {
	show := func(kinds ...string) func(string) (string, int) {
		i := 0
		return func(string) (string, int) {
			k := kinds[min(i, len(kinds)-1)]
			i++
			return fmt.Sprintf(`{"head":{"activity":{"kind":%q,"session":"c1"}}}`, k), 0
		}
	}
	n := &routeNode{routes: []route{{" ops chunk show ", show("idle")}}}
	if d, err := headroomRun(n).headIdle(5 * time.Second); err != nil || d != 0 {
		t.Errorf("idle at once: waited %s, %v", d, err)
	}
	n = &routeNode{routes: []route{{" ops chunk show ", show("clean", "clean", "idle")}}}
	if d, err := headroomRun(n).headIdle(5 * time.Second); err != nil || d < 400*time.Millisecond {
		t.Errorf("two busy reads: waited %s, %v", d, err)
	}
	n = &routeNode{routes: []route{{" ops chunk show ", show("clean")}}}
	if _, err := headroomRun(n).headIdle(time.Second); err == nil || !strings.HasPrefix(err.Error(), "product finding:") {
		t.Errorf("busy at the bound: %v", err)
	}
	n = &routeNode{routes: []route{{" ops chunk show ", func(string) (string, int) { return "", 1 }}}}
	if _, err := headroomRun(n).headIdle(time.Second); err == nil || strings.HasPrefix(err.Error(), "product finding:") {
		t.Errorf("an unreadable HEAD is not a product finding: %v", err)
	}
}

// The P10 summary carries the idle waits: how many were not zero, and the longest.
func TestSnapattachP10SummaryCountsIdleWaits(t *testing.T) {
	s := sdSummary{Real: map[string]int{}, RealFails: map[string]int{}}
	for _, ms := range []float64{0, 820, 0, 2400} {
		s.add(sdRow{Real: "1", IdleMs: ms})
	}
	if s.IdleWaits != 2 || s.IdleMaxMs != 2400 {
		t.Errorf("idle waits %d max %.0f, want 2 and 2400", s.IdleWaits, s.IdleMaxMs)
	}
	if !strings.Contains(p10Header, "idle_ms") || !strings.Contains(p10CSV(sdRow{IdleMs: 820}), "820") {
		t.Error("the p10 csv does not carry idle_ms")
	}
}

// Deleting a restore target does not take it out of its source snapshot's
// dependents: the product keeps it there (a real run: still listed 65 s after
// volume-delete answered deleted) until the operator's remove-dependent,
// ops chunk release --source --target, runs. releaseTarget runs it after the
// delete, in the run's store, and counts only an answer of state released.
func TestSnapattachReleaseRemovesTheDependent(t *testing.T) {
	answer := func(out string, code int) func(string) (string, int) {
		return func(string) (string, int) { return out, code }
	}
	for name, c := range map[string]struct {
		release func(string) (string, int)
		ok      bool
	}{
		"released":     {answer(`{"source":"v1-0a","state":"released","target":"vr001-0b"}`, 0), true},
		"not released": {answer(`{"source":"v1-0a","state":"pending","target":"vr001-0b"}`, 0), false},
		"refused":      {answer(`{"code":"not_admitted","message":"target still names the source"}`, 1), false},
		"no answer":    {answer("", 0), false},
	} {
		n := &routeNode{routes: []route{
			{" ops chunk volume-delete ", answer(`{"volume":"vr001-0b","state":"deleted"}`, 0)},
			{" ops chunk release ", c.release},
		}}
		err := headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"})
		if (err == nil) != c.ok {
			t.Errorf("%s: release %v, want ok=%v", name, err, c.ok)
		}
		del, rel := -1, -1
		for i, cmd := range n.cmds {
			if strings.Contains(cmd, " ops chunk volume-delete ") {
				del = i
			}
			if strings.Contains(cmd, " ops chunk release ") {
				rel = i
				for _, want := range []string{"--source " + shellQuote("v1"), "--target " + shellQuote("vr001"), "--master " + shellQuote("localhost:19400"),
					"--chunk-filer " + shellQuote("localhost:29388"), "--chunk-path " + shellQuote("/sd-chunks")} {
					if !strings.Contains(cmd, want) {
						t.Errorf("%s: release lacks %q: %s", name, want, cmd)
					}
				}
			}
		}
		if rel < 0 || rel < del {
			t.Errorf("%s: volume-delete at %d, release at %d: the release must follow the delete", name, del, rel)
		}
	}
}
