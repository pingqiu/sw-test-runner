package v3block

import (
	"strings"
	"testing"
	"time"
)

// The trial's decisions and the run's summary, each a way a trial or a run
// could pass without having been checked.

func TestSnapattachJudgeHandOverFault(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	in := sdInstants{Answer: at(0), HandStart: at(100), HandEnd: at(110), KillLo: at(500), KillHi: at(501)}
	row := sdRow{Name: "p10-001", HandOverErr: "hand-over: 409 attachment_path_refused"}
	if f := judge(&row, sdFacts{}, in); f == "" || row.Real != "harness-fault" {
		t.Fatalf("a hand-over refused while the holder ran: fail %q real %q", f, row.Real)
	}
	// the kill inside the call explains the error
	in.KillLo, in.KillHi = at(105), at(106)
	row = sdRow{Name: "p10-001", HandOverErr: "hand-over: connection reset"}
	if f := judge(&row, sdFacts{}, in); f != "" {
		t.Fatalf("a kill inside the call: %q", f)
	}
}

func TestSnapattachJudgeChecks(t *testing.T) {
	t0 := time.Unix(1000, 0)
	in := sdInstants{Answer: t0, KillLo: t0.Add(time.Second), KillHi: t0.Add(time.Second)}
	all := sdFacts{Restarted: true, Settled: true, Listed: true, EndRead: true, BChecked: true, EChecked: true, DExpected: 8}
	good := func() sdRow {
		v := sdVerify{OK: true, BlocksCompared: 8}
		return sdRow{Name: "p10-001", InstClass: "1", SettleSize: 8, Settle: v, B: sdB{OK: true}, E: sdE{OK: true}}
	}
	if r := good(); judge(&r, all, in) != "" || r.Real != "1" {
		t.Fatalf("a clean trial: %q %q", judge(&r, all, in), r.Real)
	}
	for name, c := range map[string]func(*sdRow, *sdFacts, *sdInstants){
		"settle compared nothing": func(r *sdRow, f *sdFacts, i *sdInstants) { r.Settle.BlocksCompared = 0 },
		"lost":                    func(r *sdRow, f *sdFacts, i *sdInstants) { i.RecSeen = t0.Add(500 * time.Millisecond) },
		"(b)":                     func(r *sdRow, f *sdFacts, i *sdInstants) { r.B = sdB{Failures: []string{"x"}} },
		"(d) LSN":                 func(r *sdRow, f *sdFacts, i *sdInstants) { r.Named, r.H, r.NamedAtLSN = true, 5, 6 },
		"(d) part": func(r *sdRow, f *sdFacts, i *sdInstants) {
			r.Named, r.H, r.NamedAtLSN = true, 5, 5
			r.D, r.DSize = &sdVerify{OK: true, BlocksCompared: 4}, 4
		},
		"(c)": func(r *sdRow, f *sdFacts, i *sdInstants) { r.C, r.CSize = &sdVerify{OK: true, BlocksCompared: 0}, 0 },
		"(e)": func(r *sdRow, f *sdFacts, i *sdInstants) { r.E = sdE{Missing: []string{"aa"}} },
	} {
		r, f, i := good(), all, in
		c(&r, &f, &i)
		if judge(&r, f, i) == "" {
			t.Errorf("%s: judged clean", name)
		}
	}
}

func TestSnapattachFinalClass(t *testing.T) {
	for _, c := range []struct {
		inst           string
		present, named bool
		want           string
	}{
		{"1", false, false, "1"},
		{"2-3", false, false, "2-3"},
		{"2-3", true, false, "ambiguous"}, // the object stored, no poll saw it
		{"4", true, false, "4"},
		{"4", true, true, "ambiguous"}, // the record landed in the last poll gap
		{"after-record", true, true, "after-record"},
		{"1", true, false, "ambiguous"},
		{"ambiguous", false, false, "ambiguous"},
	} {
		if got := finalClass(c.inst, c.present, c.named); got != c.want {
			t.Errorf("%s present=%v named=%v: %q, want %q", c.inst, c.present, c.named, got, c.want)
		}
	}
}

func TestSnapattachRequiredWindows(t *testing.T) {
	if got := strings.Join(requiredWindows([]int{1, 2, 3, 4}), ","); got != "1,2-3,4" {
		t.Errorf("windows 1-4: %s", got)
	}
	for _, o := range [][]int{{1, 2, 3, 4, 5}, {6}} {
		if got := requiredWindows(o); !strings.Contains(strings.Join(got, ","), "after-record") {
			t.Errorf("windows %v: %v lacks after-record", o, got)
		}
	}
}

func TestSnapattachSummarize(t *testing.T) {
	sum := &sdSummary{Real: map[string]int{"1": 5, "2-3": 5, "4": 5}, RealFails: map[string]int{}}
	if err := summarize(sum, 5, []string{"1", "2-3", "4"}); err != nil {
		t.Fatalf("all windows met: %v", err)
	}
	sum = &sdSummary{Real: map[string]int{"1": 5, "2-3": 5, "4": 5}, RealFails: map[string]int{}}
	if err := summarize(sum, 5, []string{"1", "2-3", "4", "after-record"}); err == nil || sum.Verdicts["after-record"] != "UNKNOWN" {
		t.Fatalf("a required window never hit: err %v verdicts %v", err, sum.Verdicts)
	}
	sum = &sdSummary{Real: map[string]int{"1": 2, "2-3": 5, "4": 5}, RealFails: map[string]int{}}
	if err := summarize(sum, 5, []string{"1", "2-3", "4"}); err == nil {
		t.Fatal("a window under min passed")
	}
}
