package stormguest

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// Window is a snapshot's capture span on the guest's clock: Invoke just
// before the snapshot command started, Complete just after it returned.
type Window struct{ Invoke, Complete int64 }

// Finding is one place where the volume disagrees with the ledger.
type Finding struct {
	Path  string   `json:"path"`
	Off   int64    `json:"off,omitempty"`
	Block bool     `json:"block,omitempty"`
	Got   string   `json:"got"`
	Want  []string `json:"want"` // the values it may hold ("absent": no such file)
}

// Absent is the value of a path with no file.
const Absent = "absent"

// Result is a verification's outcome: what it read and where it disagrees.
type Result struct {
	Blocks   int       `json:"blocks"`   // block offsets read: every block of the block file
	Files    int       `json:"files"`    // paths read
	Findings []Finding `json:"findings"` // empty: the volume holds every acknowledged write
}

// Expectation is what the block file and each path may hold.
type Expectation struct {
	BlockBytes int64
	Blocks     map[int64]map[string]bool  // written offsets; every other offset holds zeros
	Files      map[string]map[string]bool // every path the guest touched
}

// Expected is what each block offset and path may hold. With no window, it is
// the guest's final state: each acknowledged operation, in ledger order,
// replaces what its block or path held; a failed one, or an intent with no
// outcome (the guest killed mid-operation), adds what it attempted. With a
// window, it is a snapshot taken during [Invoke, Complete]: an operation
// acknowledged before Invoke replaces; one acknowledged at or after Invoke
// that started no later than Complete adds, and so do a failed or unresolved
// one that started no later than Complete; one that started after Complete is
// not there, yet its location is still checked for what it held before.
func Expected(recs []Record, w *Window) (Expectation, error) {
	invoke, complete := int64(math.MaxInt64), int64(math.MaxInt64)
	if w != nil {
		invoke, complete = w.Invoke, w.Complete
	}
	e := Expectation{Blocks: map[int64]map[string]bool{}, Files: map[string]map[string]bool{}}
	if len(recs) == 0 || recs[0].Kind != KindCreate {
		return e, errors.New("the ledger has no create record")
	}
	if recs[0].Ack >= invoke {
		return e, errors.New("the block file was not created before the window")
	}
	e.BlockBytes = recs[0].Len
	// at registers a location with what it holds before any operation.
	at := func(b Record) map[string]bool {
		if b.Op == KindBlock {
			if e.Blocks[b.Off] == nil {
				e.Blocks[b.Off] = map[string]bool{ZeroBlockSHA: true}
			}
			return e.Blocks[b.Off]
		}
		if e.Files[b.Path] == nil {
			e.Files[b.Path] = map[string]bool{Absent: true}
		}
		return e.Files[b.Path]
	}
	value := func(b Record) string {
		if b.Op == KindDelete {
			return Absent
		}
		return b.SHA
	}
	replace := func(b Record) {
		at(b)
		if b.Op == KindBlock {
			e.Blocks[b.Off] = map[string]bool{value(b): true}
		} else {
			e.Files[b.Path] = map[string]bool{value(b): true}
		}
	}
	begins := map[int64]Record{}
	for _, r := range recs[1:] {
		switch r.Kind {
		case KindBegin:
			begins[r.ID] = r
			at(r) // even a write after the window: its location must hold what it held before
		case KindBlock, KindFile, KindDelete:
			b := begins[r.ID]
			delete(begins, r.ID)
			switch {
			case r.Ack < invoke:
				replace(b)
			case b.Start <= complete:
				at(b)[value(b)] = true
			}
		case KindFailed:
			b := begins[r.ID]
			delete(begins, r.ID)
			if b.Start <= complete {
				at(b)[value(b)] = true
			}
		}
	}
	for _, b := range begins { // intents with no outcome: they may have landed
		if b.Start <= complete {
			at(b)[value(b)] = true
		}
	}
	return e, nil
}

// Verify reads the guest's directory dir (a mounted volume, or a restore of
// it) and compares it with the ledger's expectation (see Expected): every
// block of the block file and every path the guest touched.
func Verify(dir string, recs []Record, w *Window) (Result, error) {
	var res Result
	e, err := Expected(recs, w)
	if err != nil {
		return res, err
	}
	bf, err := os.Open(filepath.Join(dir, BlockFile))
	if err != nil {
		return res, fmt.Errorf("the block file: %w", err)
	}
	defer bf.Close()
	if st, err := bf.Stat(); err != nil {
		return res, err
	} else if st.Size() != e.BlockBytes {
		res.Findings = append(res.Findings, Finding{Path: BlockFile, Got: fmt.Sprintf("size %d", st.Size()), Want: []string{fmt.Sprintf("size %d", e.BlockBytes)}})
	}
	zero := map[string]bool{ZeroBlockSHA: true}
	buf := make([]byte, BlockSize)
	for off := int64(0); off < e.BlockBytes; off += BlockSize {
		want := e.Blocks[off]
		if want == nil {
			want = zero
		}
		res.Blocks++
		got := "short read"
		n, err := bf.ReadAt(buf, off)
		if n == BlockSize {
			got = sha(buf)
		} else if err != nil && !errors.Is(err, io.EOF) {
			return res, err
		}
		if !want[got] {
			res.Findings = append(res.Findings, Finding{Path: BlockFile, Off: off, Block: true, Got: got, Want: sortedKeys(want)})
		}
	}
	paths := make([]string, 0, len(e.Files))
	for p := range e.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		want := e.Files[p]
		res.Files++
		got := Absent
		if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			got = sha(b)
		} else if !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
		if !want[got] {
			res.Findings = append(res.Findings, Finding{Path: p, Got: got, Want: sortedKeys(want)})
		}
	}
	return res, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
