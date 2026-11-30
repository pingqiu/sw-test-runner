package stage2io

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"
)

func blockOf(lba uint64) []byte {
	b := make([]byte, blockBytes)
	for i := range b {
		b[i] = byte(lba) ^ byte(i)
	}
	return b
}

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestRunsAreContiguousBoundedAndSorted(t *testing.T) {
	got := runs([]uint64{9, 3, 4, 5, 6, 7, 8, 20, 21, 4}, 4)
	want := [][]uint64{{3, 4, 5, 6}, {7, 8, 9}, {20, 21}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got := runs(nil, 256); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if got := runs([]uint64{1, 2}, 0); !reflect.DeepEqual(got, [][]uint64{{1}, {2}}) {
		t.Fatalf("max below 1 is one block per run: %v", got)
	}
}

// One bad block inside a 1 MiB extent is still caught, alone: the extent is judged block by block, not as a whole.
func TestCheckRunCatchesOneBadBlockInsideAnExtent(t *testing.T) {
	run := make([]uint64, 256)
	want := map[uint64]entry{}
	var data []byte
	for i := range run {
		l := uint64(1000 + i)
		run[i] = l
		b := blockOf(l)
		want[l] = entry{LBA: l, SHA: shaOf(b), Gen: 1}
		data = append(data, b...)
	}
	ok, bad := checkRun(run, data, want)
	if len(ok) != 256 || len(bad) != 0 {
		t.Fatalf("clean extent: ok %d bad %v", len(ok), bad)
	}
	for _, at := range []int{0, 137, 255} { // first, middle and last block of the extent
		corrupt := append([]byte(nil), data...)
		corrupt[at*blockBytes+blockBytes/2] ^= 0xff // one byte of one block
		ok, bad := checkRun(run, corrupt, want)
		if len(ok) != 255 || !reflect.DeepEqual(bad, []uint64{run[at]}) {
			t.Fatalf("block %d: ok %d bad %v", at, len(ok), bad)
		}
	}
	// a block landed one LBA off (the right data at the wrong place) is caught at both places
	shifted := append([]byte(nil), data...)
	copy(shifted[10*blockBytes:11*blockBytes], data[11*blockBytes:12*blockBytes])
	if _, bad := checkRun(run, shifted, want); !reflect.DeepEqual(bad, []uint64{run[10]}) {
		t.Fatalf("misplaced block: %v", bad)
	}
}

func TestZeroRunNamesEachNonZeroBlock(t *testing.T) {
	run := []uint64{5, 6, 7}
	data := make([]byte, 3*blockBytes)
	if nz := zeroRun(run, data); len(nz) != 0 {
		t.Fatalf("%v", nz)
	}
	data[2*blockBytes+4095] = 1
	if nz := zeroRun(run, data); !reflect.DeepEqual(nz, []uint64{7}) {
		t.Fatalf("%v", nz)
	}
}
