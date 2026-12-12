package v3block

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A kill sent before the hand-over makes the hand-over fail; that is a
// window-1 trial, not a harness fault. Only a failure while the holder
// was alive (no kill sent by the call's end) is a harness fault.

func handoverAt() (func(int) time.Time, sdInstants) {
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	// trial 26's instants: the kill done at 289-305 ms, the hand-over 333-339 ms
	return at, sdInstants{Answer: at(0), KillLo: at(289), KillHi: at(305), HandStart: at(333), HandEnd: at(339)}
}

// 1. a transport error after a kill completed before the hand-over is a window-1 trial
func TestSnapattachJudgeHandOverAfterTheKillIsWindowOne(t *testing.T) {
	_, in := handoverAt()
	row := sdRow{Name: "p10-026", HandOverErr: "curl exit 7 ", InstClass: classifyKill(5, in)}
	row.Real = row.InstClass
	if f := judge(&row, sdFacts{}, in); f != "" || row.Real != "1" {
		t.Fatalf("trial 26's instants: fail %q real %q; want no fault, window 1", f, row.Real)
	}
	// an HTTP answer came: the holder was alive, a fault whenever the kill fell
	row = sdRow{Name: "p10-026", HandOverErr: "hand-over: 409 attachment_path_refused", HandOverStatus: 409, InstClass: "1"}
	if f := judge(&row, sdFacts{}, in); f == "" || row.Real != "harness-fault" {
		t.Errorf("an HTTP refusal after the kill: fail %q real %q; want the harness fault", f, row.Real)
	}
}

// 2. such a trial is held to window 1's end state
func TestSnapattachJudgeHandOverAfterTheKillHeldToWindowOne(t *testing.T) {
	_, in := handoverAt()
	all := sdFacts{Restarted: true, Settled: true, Listed: true, EndRead: true, BChecked: true, EChecked: true}
	good := func() sdRow {
		v := sdVerify{OK: true, BlocksCompared: 8}
		return sdRow{Name: "p10-026", HandOverErr: "curl exit 7 ", InstClass: "1", SettleSize: 8, Settle: v, B: sdB{OK: true}, E: sdE{OK: true}}
	}
	r := good()
	if f := judge(&r, all, in); f != "" || r.Real != "1" {
		t.Fatalf("window 1's end state: fail %q real %q", f, r.Real)
	}
	r = good()
	r.Named, r.H, r.NamedAtLSN = true, 5, 5
	if f := judge(&r, all, in); f == "" || !strings.Contains(f, "hand-over") {
		t.Errorf("named after a hand-over that never reached the holder: fail %q; want a failure", f)
	}
	r = good()
	f := all
	f.ObjPresent = true
	if fl := judge(&r, f, in); fl == "" || !strings.Contains(fl, "hand-over") {
		t.Errorf("an attachment object after a hand-over that never reached the holder: fail %q; want a failure", fl)
	}
}

// 4. no kill sent by the hand-over's end: still a fault
func TestSnapattachJudgeHandOverFailedWhileAliveStays(t *testing.T) {
	at, in := handoverAt()
	in.KillLo, in.KillHi = at(500), at(510)
	row := sdRow{Name: "p10-026", HandOverErr: "curl exit 7 "}
	if f := judge(&row, sdFacts{}, in); f == "" || row.Real != "harness-fault" {
		t.Errorf("a transport error with the kill after the call: fail %q real %q; want the harness fault", f, row.Real)
	}
	in.KillLo, in.KillHi = time.Time{}, time.Time{}
	row = sdRow{Name: "p10-026", HandOverErr: "curl exit 7 "}
	if f := judge(&row, sdFacts{}, in); f == "" || row.Real != "harness-fault" {
		t.Errorf("a transport error with no kill at all: fail %q real %q", f, row.Real)
	}
}

// 3. no hand-over once a kill has been sent: wait for its result
func TestSnapattachNoHandOverOnceTheKillIsSent(t *testing.T) {
	killed := make(chan sdKill, 1)
	var sent atomic.Bool
	sent.Store(true) // the timer fired during the dump; KILL still on its way
	go func() {
		time.Sleep(300 * time.Millisecond) // the result comes after the dump's end
		killed <- sdKill{lo: time.Unix(1, 0), hi: time.Unix(2, 0)}
	}()
	start := time.Now()
	k, got := killAfterDump(killed, &sent, false)
	if !got || k.hi.IsZero() {
		t.Fatalf("a sent kill: got %v %+v; want its result, no hand-over", got, k)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Errorf("returned before the kill's result")
	}
	// nothing sent yet: hand over at once
	var none atomic.Bool
	start = time.Now()
	if _, got := killAfterDump(make(chan sdKill, 1), &none, false); got || time.Since(start) > 100*time.Millisecond {
		t.Errorf("no kill sent: got %v after %s; want the hand-over at once", got, time.Since(start))
	}
}
