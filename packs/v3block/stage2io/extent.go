package stage2io

// Extents of stage2io's bulk I/O (main.go beside it, built against the product tree): a load, a verify and a zero
// check move contiguous LBAs in one O_DIRECT call each, and judge every block on its own.

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

const blockBytes = 4096

// runs splits LBAs into contiguous runs of at most max blocks, in ascending order; a repeated LBA is kept once.
func runs(lbas []uint64, max int) [][]uint64 {
	if max < 1 {
		max = 1
	}
	s := append([]uint64(nil), lbas...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var out [][]uint64
	for i, l := range s {
		if i > 0 && l == s[i-1] {
			continue
		}
		n := len(out)
		if n > 0 {
			r := out[n-1]
			if l == r[len(r)-1]+1 && len(r) < max {
				out[n-1] = append(r, l)
				continue
			}
		}
		out = append(out, []uint64{l})
	}
	return out
}

// checkRun judges one block at a time the data read for a run: block i of data is LBA first+i, compared with the
// sha256 its journal entry holds. It returns the LBAs that matched and those that did not; data shorter than the
// run is an error of the caller, not a mismatch.
func checkRun(run []uint64, data []byte, want map[uint64]entry) (ok, bad []uint64) {
	for i, l := range run {
		sum := sha256.Sum256(data[i*blockBytes : (i+1)*blockBytes])
		if hex.EncodeToString(sum[:]) == want[l].SHA {
			ok = append(ok, l)
		} else {
			bad = append(bad, l)
		}
	}
	return ok, bad
}

// zeroRun returns the LBAs of a run whose block in data is not all zero.
func zeroRun(run []uint64, data []byte) (nonzero []uint64) {
	for i, l := range run {
		for _, b := range data[i*blockBytes : (i+1)*blockBytes] {
			if b != 0 {
				nonzero = append(nonzero, l)
				break
			}
		}
	}
	return nonzero
}
