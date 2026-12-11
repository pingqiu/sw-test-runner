package v3block

import (
	"strings"
	"testing"
	"time"
)

// Each case is a way the run could report PASS, or a window, without having
// checked it.

func TestSnapattachAttCensusByName(t *testing.T) {
	// one missing attachment and one stray object: counts cancel, names do not
	orph, miss := attCensus([]string{"aa", "stray"}, map[string]bool{"aa": true, "bb": true})
	if strings.Join(orph, ",") != "stray" || strings.Join(miss, ",") != "bb" {
		t.Fatalf("orphans %v missing %v; want [stray] [bb]", orph, miss)
	}
	orph, miss = attCensus([]string{"aa"}, map[string]bool{"aa": true})
	if len(orph)+len(miss) != 0 {
		t.Fatalf("exact set: orphans %v missing %v", orph, miss)
	}
}

func TestSnapattachVerifyMustCompare(t *testing.T) {
	for _, c := range []struct {
		v    sdVerify
		size int
		ok   bool
	}{
		{sdVerify{OK: true, BlocksCompared: 12}, 12, true},
		{sdVerify{OK: true, BlocksCompared: 0}, 0, false},   // compared nothing
		{sdVerify{OK: true, BlocksCompared: 0}, 12, false},  // compared nothing of 12
		{sdVerify{OK: true, BlocksCompared: 10}, 12, false}, // compared part
		{sdVerify{OK: false, BlocksCompared: 12, MismatchedCount: 1}, 12, false},
	} {
		if err := verifyCovers(c.v, c.size); (err == nil) != c.ok {
			t.Errorf("%+v size %d: err %v, want ok=%v", c.v, c.size, err, c.ok)
		}
	}
}

func TestSnapattachClassifyKill(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	base := sdInstants{Answer: at(0), HandStart: at(100), HandEnd: at(110), AttNotSeen: at(400), AttSeen: at(450),
		RecNotSeen: at(700), RecSeen: at(750)}
	kill := func(lo, hi int) sdInstants { in := base; in.KillLo, in.KillHi = at(lo), at(hi); return in }
	for _, c := range []struct {
		drawn int
		in    sdInstants
		want  string
	}{
		{1, kill(50, 52), "1"},
		{2, kill(105, 107), "2-3"}, // inside the hand-over call
		{3, kill(300, 302), "2-3"},
		{3, kill(420, 422), "ambiguous"}, // between the last poll without the object and the first with it
		{4, kill(500, 502), "4"},
		{4, kill(800, 802), "after-record"}, // drawn in 4, fell after the record was seen
		{5, kill(720, 722), "ambiguous"},    // the record's own uncertainty
		{2, kill(99, 101), "ambiguous"},     // straddles the hand-over's start
	} {
		if got := classifyKill(c.drawn, c.in); got != c.want {
			t.Errorf("drawn %d, kill %v: %q, want %q", c.drawn, c.in.KillLo.Sub(t0), got, c.want)
		}
	}
	// no hand-over made: window 1 wherever the kill fell
	in := sdInstants{Answer: at(0), KillLo: at(900), KillHi: at(901)}
	if got := classifyKill(1, in); got != "1" {
		t.Errorf("no hand-over: %q", got)
	}
	// the object never seen but the record seen: the kill before the record cannot be placed
	in = sdInstants{Answer: at(0), HandStart: at(100), HandEnd: at(110), RecNotSeen: at(700), RecSeen: at(750), KillLo: at(500), KillHi: at(501)}
	if got := classifyKill(4, in); got != "ambiguous" {
		t.Errorf("object unseen: %q", got)
	}
}

func TestSnapattachLostSnapshot(t *testing.T) {
	t0 := time.Unix(1000, 0)
	seen := sdInstants{RecSeen: t0, KillLo: t0.Add(time.Millisecond)}
	if !lostSnapshot(seen, false) {
		t.Error("success seen before the kill, not listed after: must be lost")
	}
	if lostSnapshot(seen, true) {
		t.Error("listed: not lost")
	}
	if lostSnapshot(sdInstants{KillLo: t0}, false) {
		t.Error("success never seen: not listed is allowed")
	}
	if lostSnapshot(sdInstants{RecSeen: t0.Add(time.Second), KillLo: t0}, false) {
		t.Error("success seen only after the kill was sent: not decided by it")
	}
}

func TestSnapattachSparesNeeded(t *testing.T) {
	if got := sparesNeeded(10, 5); got != 60 { // 50 (d) + 2 samples a window
		t.Errorf("10 x 5: %d, want 60", got)
	}
	if got := sparesNeeded(1, 2); got != 4 {
		t.Errorf("1 x 2: %d, want 4", got)
	}
}

func TestSnapattachWindowVerdicts(t *testing.T) {
	v := windowVerdicts(map[string]int{"1": 3, "4": 6, "2-3": 7}, map[string]int{"2-3": 1}, 5)
	if v["1"] != "UNKNOWN" || v["4"] != "PASS" || v["2-3"] != "FAIL" {
		t.Fatalf("verdicts %v", v)
	}
}
