package main

import (
	"math/bits"
	"sort"
)

// Quantiles in parts per 10,000, so the rank is integer arithmetic that
// m1-table.py repeats exactly: p50, p99, p99.9.
var quantiles = []int64{5000, 9900, 9990}

// nearestRank is the nearest-rank percentile of sorted samples: the value at
// rank ceil(q*n/10000), 1-based. nil for no samples (never 0).
func nearestRank(sorted []int64, q int64) *int64 {
	n := int64(len(sorted))
	if n == 0 {
		return nil
	}
	rank := (n*q + 9999) / 10000 // ceil(q*n/10000)
	if rank < 1 {
		rank = 1
	}
	v := sorted[rank-1]
	return &v
}

func percentiles(samples []int64) (p50, p99, p999 *int64) {
	s := append([]int64(nil), samples...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	return nearestRank(s, quantiles[0]), nearestRank(s, quantiles[1]), nearestRank(s, quantiles[2])
}

// hdr is an exact-count log-linear histogram of non-negative durations: 128
// buckets per power of two above 128 ns, one bucket per nanosecond below.
// Each bucket keeps the exact number of values in [lo, hi), so a
// percentile read from it is bounded by its bucket (relative width < 1/128).
type hdr struct {
	counts map[int64]int64 // bucket lo -> count
	n      int64
}

const hdrSub = 128

func hdrBucket(v int64) (lo, hi int64) {
	if v < hdrSub {
		if v < 0 {
			v = 0
		}
		return v, v + 1
	}
	e := int64(63-bits.LeadingZeros64(uint64(v))) - 7 // v >> e in [128, 256)
	lo = (v >> e) << e
	return lo, lo + (1 << e)
}

func (h *hdr) add(v int64) {
	if h.counts == nil {
		h.counts = map[int64]int64{}
	}
	lo, _ := hdrBucket(v)
	h.counts[lo]++
	h.n++
}

// buckets returns [lo, hi, count] for every non-empty bucket, ascending.
func (h *hdr) buckets() [][3]int64 {
	out := make([][3]int64, 0, len(h.counts))
	for lo, c := range h.counts {
		_, hi := hdrBucket(lo)
		out = append(out, [3]int64{lo, hi, c})
	}
	sort.Slice(out, func(a, b int) bool { return out[a][0] < out[b][0] })
	return out
}
