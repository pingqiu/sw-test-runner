package v3block

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

// The snapshot-attachment action's pure parts: curl's tail, the kill windows and their draw, the
// restore sample, the orphan count, the CSV rows against their headers.

func TestSnapattachParseCurlTail(t *testing.T) {
	status, body, d, err := parseCurlTail("{\"token\":\"x\"}\n200 0.012345", 0, "")
	if err != nil || status != 200 || body != `{"token":"x"}` || d != 12345*time.Microsecond {
		t.Fatalf("got %d %q %v %v", status, body, d, err)
	}
	if status, body, _, err := parseCurlTail("\n404 0.001", 0, ""); err != nil || status != 404 || body != "" {
		t.Fatalf("empty body: %d %q %v", status, body, err)
	}
	for _, c := range []struct {
		out  string
		code int
	}{{"no tail", 0}, {"x\n200", 0}, {"x\nabc 0.1", 0}, {"x\n200 0.1", 7}} {
		if _, _, _, err := parseCurlTail(c.out, c.code, ""); err == nil {
			t.Errorf("%q code %d: accepted", c.out, c.code)
		}
	}
}

func TestSnapattachWindows(t *testing.T) {
	w := windows(400, 2000, 2600)
	want := map[int]sdWindow{
		1: {From: "answer", Lo: 0, Hi: 400, NoHandOver: true},
		2: {From: "handover", Lo: 0, Hi: 200},
		3: {From: "handover", Lo: 200, Hi: 2000},
		4: {From: "att", Lo: 0, Hi: 600},
		5: {From: "answer", Lo: 0, Hi: 3000},
	}
	if len(w) != 5 {
		t.Fatalf("%d windows", len(w))
	}
	for k, v := range want {
		if w[k] != v {
			t.Errorf("window %d = %+v, want %+v", k, w[k], v)
		}
	}
	// window 4 never empty, even when the record lands with the object
	if w4 := windows(400, 2000, 1500)[4]; w4.Hi <= w4.Lo {
		t.Errorf("window 4 empty: %+v", w4)
	}
	rng := rand.New(rand.NewSource(1))
	for k, v := range w {
		for i := 0; i < 1000; i++ {
			d := ms(v.draw(rng))
			if d < v.Lo || d >= v.Hi {
				t.Fatalf("window %d drew %.3f outside [%v,%v)", k, d, v.Lo, v.Hi)
			}
		}
	}
}

func TestSnapattachSampled(t *testing.T) {
	var got []int
	for i := 0; i < 10; i++ {
		if sampled(i, 10) {
			got = append(got, i)
		}
	}
	if len(got) != 2 || got[0] != 4 || got[1] != 9 {
		t.Fatalf("10 trials sample %v, want [4 9]", got)
	}
	if !sampled(0, 1) || !sampled(2, 3) {
		t.Fatal("a window's last trial is always sampled")
	}
}

func TestSnapattachOrphans(t *testing.T) {
	for _, c := range []struct{ objects, named, want int }{{1, 1, 0}, {3, 1, 2}, {0, 1, 0}, {0, 0, 0}} {
		if got := orphans(c.objects, c.named); got != c.want {
			t.Errorf("orphans(%d,%d) = %d, want %d", c.objects, c.named, got, c.want)
		}
	}
	if got := newNames([]string{"a", "b"}, []string{"b", "c", "a", "d"}); strings.Join(got, ",") != "c,d" {
		t.Errorf("newNames = %v", got)
	}
	if median([]float64{5, 1, 3}) != 3 || median(nil) != 0 {
		t.Error("median")
	}
}

func TestSnapattachRowsMatchHeaders(t *testing.T) {
	v := &sdVerify{OK: true, BlocksCompared: 4096}
	row := sdRow{Trial: 7, Window: 4, DelayMs: 12.5, Named: true, Settle: sdVerify{OK: true}, B: sdB{OK: true}, C: v, D: v,
		E: sdE{Before: 1, After: 0}, Fail: "a, \"quoted\" reason"}
	cols := func(s string) int { // commas outside quotes
		n, q := 1, false
		for _, r := range s {
			switch {
			case r == '"':
				q = !q
			case r == ',' && !q:
				n++
			}
		}
		return n
	}
	if got, want := cols(p10CSV(row)), cols(p10Header); got != want {
		t.Fatalf("p10 row has %d columns, header %d: %s", got, want, p10CSV(row))
	}
	if !strings.Contains(p10CSV(row), "ok/4096") {
		t.Errorf("p10 row does not carry its denominator: %s", p10CSV(row))
	}
	if verdict(nil, true) != "skipped" || verdict(&sdVerify{BlocksCompared: 3}, false) != "FAIL/3" {
		t.Error("verdict")
	}
	if cols(p8Header) != 8 {
		t.Errorf("p8 header has %d columns", cols(p8Header))
	}
}
