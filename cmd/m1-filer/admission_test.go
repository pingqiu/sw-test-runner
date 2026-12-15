package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Red (review item 2): a fill that leaves one chunk missing (one create
// lost, unknown, under a live context) does not establish its target: it
// fails, its step record says established false with the counted
// occupancy, and no measure at that N is admitted. A complete fill is
// established and admits its N.
func TestAFailedFillDoesNotAdmitItsPoint(t *testing.T) {
	for _, lose := range []bool{true, false} {
		f := newFake()
		if lose {
			f.lose = map[uint64]bool{37: true}
		}
		hp := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := openHistory(hp)
		if err != nil {
			t.Fatal(err)
		}
		d, err := newDriver(h, f, 100)
		if err != nil {
			t.Fatal(err)
		}
		ferr := d.fill(context.Background(), fillOpts{point: "n200", target: 200, c: 4})
		if err := h.close(); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(hp)
		var step map[string]any
		for _, r := range records(t, b) {
			if r["k"] == "step" {
				step = r
			}
		}
		ok, aerr := admitted(hp, 200)
		if aerr != nil {
			t.Fatal(aerr)
		}
		if lose {
			if ferr == nil || ok || step["established"] != false || step["present_after"] != float64(199) || step["unknown"] != float64(1) {
				t.Fatalf("a lost create: fill error %v, admitted %v, step %v", ferr, ok, step)
			}
		} else if ferr != nil || !ok || step["established"] != true || step["present_after"] != float64(200) {
			t.Fatalf("a complete fill: fill error %v, admitted %v, step %v", ferr, ok, step)
		}
		if ok2, _ := admitted(hp, 300); ok2 {
			t.Fatalf("N=300 admitted with no fill of it")
		}
	}
}
