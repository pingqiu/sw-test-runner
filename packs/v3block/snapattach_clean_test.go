package v3block

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// cleanHead fakes what check (e) reads: att/ holding the trial's object until
// a cleaning reclaims it, and the holder's log, where a cleaning pass prints
// "blockvolume: maintenance volume=<v> clean=<session> ...". Like the product
// (a holder started again waits for its first cut attempt before cleaning),
// a restarted holder cleans only once a cut ran; otherwise a delete cleans.
type cleanHead struct {
	mu        sync.Mutex
	restarted bool
	cut       bool
	deleted   bool
	cleaned   bool
	cutAnswer string
	cutCode   int
	never     bool // the holder never cleans
	logLag    int  // reads of the log that miss the pass after att/ shows it
}

func (h *cleanHead) node() *routeNode {
	return &routeNode{routes: []route{
		{" ops chunk cut ", func(string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.cutCode == 0 {
				h.cut = true
			}
			return h.cutAnswer, h.cutCode
		}},
		{"/chunk/snapshot/delete", func(cmd string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.deleted = true
			h.cleaned = !h.never && (!h.restarted || h.cut)
			return `{"volumeID":"v1","name":"p10-002","state":"deleted"}` + "\n200 0.001", 0
		}},
		{"wc -l", func(string) (string, int) { return "40\n", 0 }},
		{"blockvolume: maintenance volume=", func(cmd string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if !strings.Contains(cmd, "tail -n +41 ") {
				return "", 1
			}
			if h.cleaned && h.logLag > 0 {
				h.logLag--
				return "", 1
			}
			if h.cleaned {
				return "blockvolume: maintenance volume=v1 clean=c-0123abcd\n", 0
			}
			return "", 1
		}},
		{"python3 -I -c", func(string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.cleaned {
				return "s0sha\n", 0
			}
			return "s0sha\ntrialsha\n", 0
		}},
	}}
}

func cleanRun(h *cleanHead) (*sdRun, *routeNode) {
	n := h.node()
	r := headroomRun(n)
	r.v.LayoutID = "0a1b2c3d0a1b2c3d0a1b2c3d0a1b2c3d"
	r.v.Log = "/w/vol/a-v1.1797013055900621317.log"
	r.restarted = h.restarted
	return r, n
}

func shortClean(t *testing.T, d time.Duration) {
	b := sdCleanBound
	sdCleanBound = d
	t.Cleanup(func() { sdCleanBound = b })
}

const cutOK = `{"volumeID":"v1","cutID":"k1","cutLSN":19575,"headGen":140}`

func indexOf(cmds []string, key string) int {
	for i, c := range cmds {
		if strings.Contains(c, key) {
			return i
		}
	}
	return -1
}

func TestSnapattachECutsAfterARestart(t *testing.T) {
	shortClean(t, 5*time.Second)
	h := &cleanHead{restarted: true, cutAnswer: cutOK}
	r, n := cleanRun(h)
	e, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true)
	if err != nil {
		t.Fatal(err)
	}
	cut, del := indexOf(n.cmds, " ops chunk cut "), indexOf(n.cmds, "/chunk/snapshot/delete")
	if cut < 0 || cut > del {
		t.Fatalf("cut at %d, delete at %d: a restarted holder cleans only after a cut, so (e) cuts before its delete", cut, del)
	}
	for _, want := range []string{"--volume " + shellQuote("v1"), "--status-addr " + shellQuote("localhost:19501")} {
		if !strings.Contains(n.cmds[cut], want) {
			t.Errorf("cut lacks %q: %s", want, n.cmds[cut])
		}
	}
	if !e.OK || !e.Cleaned || e.CleanSession != "c-0123abcd" || !strings.Contains(e.Cut, "19575") {
		t.Errorf("e = %+v; want OK, the cleaning c-0123abcd seen, the cut recorded with its LSN", e)
	}
	if r.restarted {
		t.Errorf("the cut did not clear the restart")
	}
}

func TestSnapattachENoCutWithoutARestart(t *testing.T) {
	shortClean(t, 5*time.Second)
	h := &cleanHead{}
	r, n := cleanRun(h)
	e, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true)
	if err != nil {
		t.Fatal(err)
	}
	if indexOf(n.cmds, " ops chunk cut ") >= 0 {
		t.Errorf("a cut without a restart")
	}
	if !e.OK || !e.Cleaned || e.Cut != "" {
		t.Errorf("e = %+v; want OK with the cleaning seen and no cut", e)
	}
}

func TestSnapattachECleaningRanOnlyWhenSeen(t *testing.T) {
	shortClean(t, 300*time.Millisecond)
	h := &cleanHead{never: true}
	r, _ := cleanRun(h)
	e, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true)
	if err != nil {
		t.Fatal(err)
	}
	if e.Cleaned || e.CleanSession != "" || e.OK {
		t.Errorf("e = %+v; a delete with no cleaning in the holder's log is not a cleaning", e)
	}
	row := &sdRow{E: e}
	if got := judge(row, sdFacts{Listed: true, EndRead: true, EChecked: true}, sdInstants{}); !strings.Contains(got, "no cleaning") {
		t.Errorf("judge: %q; want it to say no cleaning ran", got)
	}
}

func TestSnapattachECutMustSucceed(t *testing.T) {
	shortClean(t, 300*time.Millisecond)
	for name, c := range map[string]struct {
		out  string
		code int
	}{
		"refused":      {`{"code":"not_admitted","message":"fenced"}`, 1},
		"other volume": {`{"volumeID":"v2","cutID":"k1","cutLSN":5,"headGen":9}`, 0},
		"no lsn":       {`{"volumeID":"v1","cutID":"k1","headGen":9}`, 0},
		"no answer":    {"", 0},
	} {
		h := &cleanHead{restarted: true, cutAnswer: c.out, cutCode: c.code}
		r, n := cleanRun(h)
		if _, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true); err == nil || !strings.Contains(err.Error(), "cut") {
			t.Errorf("%s: %v, want an error naming the cut", name, err)
		}
		if indexOf(n.cmds, "/chunk/snapshot/delete") >= 0 {
			t.Errorf("%s: the delete ran after a failed cut", name)
		}
	}
}

func TestSnapattachEWaitsForTheCleaningLine(t *testing.T) {
	// att/ is clean before the holder's log reports the pass: (e) still
	// waits for the pass, so cleaning_ran is never a guess
	shortClean(t, 5*time.Second)
	h := &cleanHead{logLag: 2}
	r, _ := cleanRun(h)
	e, err := r.checkE(map[string]bool{"s0sha": true}, "p10-002", true)
	if err != nil {
		t.Fatal(err)
	}
	if !e.OK || !e.Cleaned || e.CleanSession != "c-0123abcd" {
		t.Errorf("e = %+v; want OK with the pass seen once the log reports it", e)
	}
}
