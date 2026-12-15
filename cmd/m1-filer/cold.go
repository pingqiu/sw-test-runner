package main

import (
	"os"
	"path/filepath"
	"time"
)

// coldMaxResident is the ruled bound: a cold point with more than 5% of its
// store's bytes in the page cache just before its measure is not cold.
const coldMaxResident = 0.05

// Cold-point types, as recorded and as the table reads them.
const (
	typeCold           = "cold"
	typeColdNotCold    = "cold_not_cold"
	typeColdUnmeasured = "cold_unmeasured" // no residency could be read: never judged as cold
)

// residencyRec is the page-cache residency of the filer's store files (mincore
// over each file), read by the evict phase before and after its eviction and
// by a cold measure just before it starts; the latter carries the point's
// type.
type residencyRec struct {
	K        string   `json:"k"`
	Inv      int64    `json:"inv"`
	Point    string   `json:"point"`
	When     string   `json:"when"` // before-evict | after-evict | before-measure
	Dir      string   `json:"dir"`
	Files    int64    `json:"files"`
	Bytes    int64    `json:"bytes"`
	Resident int64    `json:"resident_bytes"`
	Fraction *float64 `json:"fraction"` // nil: not measured
	Max      float64  `json:"max,omitempty"`
	Typed    string   `json:"typed,omitempty"`
	Err      string   `json:"err,omitempty"`
	T        int64    `json:"t_ns"`
}

// residencyOf reads the residency of every regular file under dir; tests
// replace it.
var residencyOf = func(dir string) (files, bytes, resident int64, err error) {
	err = filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !de.Type().IsRegular() {
			return nil
		}
		n, r, err := fileResidency(p)
		if err != nil {
			return err
		}
		files, bytes, resident = files+1, bytes+n, resident+r
		return nil
	})
	return
}

// coldType types a cold point by the residency just before its measure:
// unmeasured (no fraction) is never cold; more than max resident is not
// cold.
func coldType(fraction *float64, max float64) string {
	switch {
	case fraction == nil:
		return typeColdUnmeasured
	case *fraction > max:
		return typeColdNotCold
	}
	return typeCold
}

// residency reads and records the store's residency; with typed, the record
// carries the cold point's type.
func residency(h *history, dir, point, when string, typed bool) residencyRec {
	r := residencyRec{K: "residency", Inv: h.inv, Point: point, When: when, Dir: dir, T: time.Now().UnixNano()}
	if dir == "" {
		r.Err = "no --filer-store-dir"
	} else if f, b, res, err := residencyOf(dir); err != nil {
		r.Err = err.Error()
	} else {
		r.Files, r.Bytes, r.Resident = f, b, res
		if b > 0 {
			fr := float64(res) / float64(b)
			r.Fraction = &fr
		}
	}
	if typed {
		r.Max = coldMaxResident
		r.Typed = coldType(r.Fraction, coldMaxResident)
	}
	h.put(r)
	return r
}
