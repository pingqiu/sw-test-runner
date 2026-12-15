package main

import (
	"bytes"
	"errors"
	"testing"
)

// Red: a cold point is typed by its store's page-cache residency read just
// before its measure: at most 5% resident is cold; more is cold_not_cold;
// a residency that could not be read is cold_unmeasured (never judged as
// cold). The record carries the bytes, the resident bytes, the fraction,
// the bound and the type.
func TestColdPointIsTypedByResidency(t *testing.T) {
	cases := []struct {
		bytes, resident int64
		err             error
		want            string
	}{
		{1000, 0, nil, typeCold},
		{1000, 50, nil, typeCold}, // exactly 5%
		{1000, 51, nil, typeColdNotCold},
		{1000, 1000, nil, typeColdNotCold},
		{0, 0, nil, typeColdUnmeasured}, // an empty store: no fraction
		{0, 0, errors.New("residency needs Linux (mincore)"), typeColdUnmeasured},
	}
	saved := residencyOf
	defer func() { residencyOf = saved }()
	for _, c := range cases {
		residencyOf = func(string) (int64, int64, int64, error) { return 3, c.bytes, c.resident, c.err }
		var out bytes.Buffer
		h := newHistory(&out, nil)
		r := residency(h, "/store", "cold", "before-measure", true)
		if err := h.flush(); err != nil {
			t.Fatal(err)
		}
		rs := records(t, out.Bytes())
		if r.Typed != c.want || len(rs) != 1 || rs[0]["typed"] != c.want || rs[0]["k"] != "residency" {
			t.Errorf("%d of %d resident (%v): typed %q, record %v; want %s", c.resident, c.bytes, c.err, r.Typed, rs, c.want)
		}
		if c.err == nil && c.bytes > 0 && (r.Fraction == nil || *r.Fraction != float64(c.resident)/float64(c.bytes)) {
			t.Errorf("fraction %v", r.Fraction)
		}
	}
	// the eviction's own readings are not typed
	residencyOf = func(string) (int64, int64, int64, error) { return 1, 100, 100, nil }
	var out bytes.Buffer
	if r := residency(newHistory(&out, nil), "/store", "cold-evict", "before-evict", false); r.Typed != "" {
		t.Errorf("an eviction reading typed %q", r.Typed)
	}
}
