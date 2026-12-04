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

// Result is a verification's outcome: what it checked and where it disagrees.
type Result struct {
	Blocks   int       `json:"blocks"`   // block offsets checked
	Files    int       `json:"files"`    // paths checked
	Skipped  int       `json:"skipped"`  // offsets or paths no value can be expected for (a stuck operation)
	Findings []Finding `json:"findings"` // empty: the volume holds every acknowledged write
}

const unknown = "?" // an operation whose value is not known (stuck without a value)

// Expected is what each block offset and path may hold. With no window, it
// is the guest's final state: every acknowledged operation, in ledger order,
// replaces what its block or path held; a failed or stuck one adds what it
// attempted (it may or may not have landed). With a window, it is a snapshot
// taken during [Invoke, Complete]: an operation acknowledged before Invoke
// replaces; one that overlaps the window (acknowledged at or after Invoke and
// started no later than Complete), or failed or stuck having started no
// later than Complete, adds; one started after Complete is not there.
func Expected(recs []Record, w *Window) (blockBytes int64, blocks, files map[string]map[string]bool, err error) {
	invoke, complete := int64(math.MaxInt64), int64(math.MaxInt64)
	if w != nil {
		invoke, complete = w.Invoke, w.Complete
	}
	blocks, files = map[string]map[string]bool{}, map[string]map[string]bool{}
	// set records v for k: the only value (replace), or one more it may hold.
	set := func(m map[string]map[string]bool, k string, v string, replace bool) {
		if replace {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	start := func(k string, m map[string]map[string]bool, initial string) {
		if m[k] == nil {
			m[k] = map[string]bool{initial: true}
		}
	}
	for _, r := range recs {
		if r.Start > complete {
			continue
		}
		before := r.Ack != 0 && r.Ack < invoke && (r.Kind == KindBlock || r.Kind == KindFile || r.Kind == KindDelete)
		switch {
		case r.Kind == KindFile && r.Path == BlockFile:
			if !before {
				return 0, nil, nil, errors.New("the block file was not created before the window")
			}
			blockBytes = r.Len
		case r.Kind == KindBlock || ((r.Kind == KindFailed || r.Kind == KindStuck) && r.Op == KindBlock):
			k := fmt.Sprint(r.Off)
			start(k, blocks, ZeroBlockSHA)
			v := r.SHA
			if v == "" {
				v = unknown
			}
			set(blocks, k, v, before)
		case r.Kind == KindFile || r.Kind == KindDelete || r.Kind == KindFailed || r.Kind == KindStuck:
			start(r.Path, files, Absent)
			v := r.SHA
			if r.Kind == KindDelete || r.Op == KindDelete {
				v = Absent
			} else if v == "" {
				v = unknown
			}
			set(files, r.Path, v, before)
		}
	}
	if blockBytes == 0 {
		return 0, nil, nil, errors.New("the ledger has no block file record")
	}
	return blockBytes, blocks, files, nil
}

// Verify reads the guest's directory dir (a mounted volume, or a restore of
// it) and compares it with the ledger's expectation (see Expected).
func Verify(dir string, recs []Record, w *Window) (Result, error) {
	var res Result
	size, blocks, files, err := Expected(recs, w)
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
	} else if st.Size() != size {
		res.Findings = append(res.Findings, Finding{Path: BlockFile, Got: fmt.Sprintf("size %d", st.Size()), Want: []string{fmt.Sprintf("size %d", size)}})
	}
	buf := make([]byte, BlockSize)
	for _, k := range sortedKeys(blocks) {
		want := blocks[k]
		if want[unknown] {
			res.Skipped++
			continue
		}
		var off int64
		fmt.Sscan(k, &off)
		res.Blocks++
		got := "short read"
		if n, err := bf.ReadAt(buf, off); n == BlockSize {
			got = sha(buf)
		} else if err != nil && !errors.Is(err, io.EOF) {
			return res, err
		}
		if !want[got] {
			res.Findings = append(res.Findings, Finding{Path: BlockFile, Off: off, Block: true, Got: got, Want: sortedKeys(want)})
		}
	}
	for _, p := range sortedKeys(files) {
		want := files[p]
		if want[unknown] {
			res.Skipped++
			continue
		}
		res.Files++
		got := Absent
		if b, err := os.ReadFile(filepath.Join(dir, p)); err == nil {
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

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
