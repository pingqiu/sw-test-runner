package v3block

import (
	"strings"
	"testing"
	"time"
)

const w4sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// headAtt answers a HEAD on att/<sha>: miss times 404, then 200.
func headAtt(miss int) *routeNode {
	n := 0
	return &routeNode{routes: []route{{"/att/" + w4sha, func(cmd string) (string, int) {
		if n < miss {
			n++
			return "404", 0
		}
		return "200", 0
	}}}}
}

func w4Run(node *routeNode) *sdRun {
	r := headroomRun(node)
	r.v.LayoutID = "0a1b2c3d0a1b2c3d0a1b2c3d0a1b2c3d"
	return r
}

func TestSnapattachAttHasStatsTheOnePath(t *testing.T) {
	for _, c := range []struct {
		answer string
		has    bool
		err    bool
	}{{"200", true, false}, {"404", false, false}, {"500", false, true}, {"", false, true}} {
		n := &routeNode{routes: []route{{"/att/" + w4sha, func(string) (string, int) { return c.answer, 0 }}}}
		has, err := w4Run(n).attHas(w4sha)
		if has != c.has || (err != nil) != c.err {
			t.Errorf("answer %q: has %v err %v, want %v err %v", c.answer, has, err, c.has, c.err)
		}
		for _, cmd := range n.cmds {
			if strings.Contains(cmd, "limit=") || strings.Contains(cmd, "python3") {
				t.Errorf("answer %q: listed att/ instead of a HEAD on the one path: %s", c.answer, cmd)
			}
		}
		if len(n.cmds) != 1 || !strings.Contains(n.cmds[0], "-I") {
			t.Errorf("answer %q: want one HEAD, got %v", c.answer, n.cmds)
		}
	}
}

func TestSnapattachAttHasFailingCommandIsAnError(t *testing.T) {
	// a curl that fails (refused, timed out) is not "absent", whatever it
	// printed: an absent
	// would stamp "not seen" and could move a kill's class
	for _, code := range []int{7, 28} {
		n := &routeNode{routes: []route{{"/att/" + w4sha, func(string) (string, int) { return "404", code }}}}
		if has, err := w4Run(n).attHas(w4sha); has || err == nil {
			t.Errorf("curl exit %d: has %v err %v, want an error", code, has, err)
		}
	}
	n := headAtt(0)
	n.routes = append([]route{{"/att/" + w4sha, func(string) (string, int) { return "404", 7 }}}, n.routes...)
	r := w4Run(n)
	o := &sdObserver{r: r, stopCh: make(chan struct{}), attCh: make(chan struct{}), recCh: make(chan struct{}), polls: map[string]int{}, busy: map[string]time.Duration{}}
	o.watchAtt(w4sha)
	time.Sleep(150 * time.Millisecond)
	o.stop()
	if !o.in.AttNotSeen.IsZero() || !o.in.AttSeen.IsZero() {
		t.Errorf("a failing check stamped instants: not seen %v, seen %v", o.in.AttNotSeen, o.in.AttSeen)
	}
}

func TestSnapattachWatchAttPollsAtTheRecordPeriod(t *testing.T) {
	// four misses: at the record poll's 20 ms the object is seen in about
	// 80 ms; at the old 50 ms it would take 200 ms or more
	n := headAtt(4)
	r := w4Run(n)
	o := &sdObserver{r: r, stopCh: make(chan struct{}), attCh: make(chan struct{}), recCh: make(chan struct{}), polls: map[string]int{}, busy: map[string]time.Duration{}}
	start := time.Now()
	o.watchAtt(w4sha)
	select {
	case <-o.attCh:
	case <-time.After(5 * time.Second):
		o.stop()
		t.Fatal("the object was never seen")
	}
	took := time.Since(start)
	o.stop()
	if took > 170*time.Millisecond {
		t.Errorf("seen after %s and 5 polls: the att/ poll is slower than the record poll's 20 ms", took)
	}
	if o.attSeen().IsZero() || o.in.AttNotSeen.IsZero() || !o.in.AttNotSeen.Before(o.attSeen()) {
		t.Errorf("instants not seen %v, seen %v", o.in.AttNotSeen, o.attSeen())
	}
}

func TestSnapattachWindow4KillsAtOnce(t *testing.T) {
	w := windows(40, 300, 420)[4]
	if w.From != "att" || w.Lo != 0 || w.Hi != 0 {
		t.Errorf("window 4 = %+v, want from att, delay 0", w)
	}
	for _, k := range []int{1, 2, 3, 5} {
		if ww := windows(40, 300, 420)[k]; ww.Hi <= ww.Lo {
			t.Errorf("window %d lost its drawn delay: %+v", k, ww)
		}
	}
}

func TestSnapattachAttToRecGap(t *testing.T) {
	t0 := time.Now()
	in := sdInstants{AttSeen: t0.Add(440 * time.Millisecond), RecSeen: t0.Add(424 * time.Millisecond)}
	if g := attToRec(in); g == nil || *g != -16 {
		t.Errorf("gap %v, want -16 (the record seen first)", g)
	}
	if g := attToRec(sdInstants{RecSeen: t0}); g != nil {
		t.Errorf("gap %v without the object seen, want none", *g)
	}
	var sum sdSummary
	sum.Real, sum.RealFails = map[string]int{}, map[string]int{}
	for _, g := range []float64{-16, -13} {
		g := g
		sum.add(sdRow{Window: 4, Real: "after-record", AttToRecMs: &g})
	}
	sum.add(sdRow{Window: 1, Real: "1", AttToRecMs: new(float64)})
	sum.Real["1"], sum.Real["2-3"] = 5, 5
	err := summarize(&sum, 1, []string{"1", "2-3", "4"})
	if err == nil || !strings.Contains(err.Error(), "4=UNKNOWN") || !strings.Contains(err.Error(), "-16") || !strings.Contains(err.Error(), "-13") {
		t.Errorf("summary error %v: want 4=UNKNOWN with the drawn-4 gaps -16 and -13 ms", err)
	}
	if len(sum.W4Gaps) != 2 {
		t.Errorf("window-4 gaps %v, want only the two drawn-4 trials'", sum.W4Gaps)
	}
}
