// Package stage2io holds the journal of the stage2io command (main.go beside it, built against the product tree):
// its entry, its writer and its reader, testable here. The command's build copies this file next to main.go as
// package main (the scenario's build step), so both use one source.
package stage2io

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// entry is one journaled block: written and covered by a successful flush before it is appended.
type entry struct {
	LBA uint64 `json:"lba"`
	SHA string `json:"sha"`
	Gen uint64 `json:"gen"`
}

// appendEntries writes entries, one JSON line each; the first write error is returned (the journal is then not
// evidence of the blocks after it).
func appendEntries(w io.Writer, es []entry) error {
	for _, e := range es {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// readJournal reads a journal whole: the last entry per LBA wins (a higher generation is a later overwrite). Any
// line that is not a complete entry, a read error, two different contents for one LBA and generation, and (with
// expect >= 0) another number of distinct LBAs than expect are errors: a journal that is not whole proves nothing,
// and nothing in it is read as evidence.
func readJournal(r io.Reader, expect int) (map[uint64]entry, error) {
	last := map[uint64]entry{}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		var e entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || len(e.SHA) != 64 || e.Gen == 0 {
			return nil, fmt.Errorf("journal line %d is not an entry", n)
		}
		if p, ok := last[e.LBA]; ok && p.Gen == e.Gen && p.SHA != e.SHA {
			return nil, fmt.Errorf("journal line %d: lba %d generation %d has two contents", n, e.LBA, e.Gen)
		}
		if p, ok := last[e.LBA]; !ok || e.Gen >= p.Gen {
			last[e.LBA] = e
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	if expect >= 0 && len(last) != expect {
		return nil, fmt.Errorf("journal holds %d blocks, the load is %d: it does not cover the load", len(last), expect)
	}
	return last, nil
}
