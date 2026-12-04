// Package stormguest is the storm's guest workload on one mounted volume and
// the check of what it acknowledged.
//
// The guest does two kinds of work on its volume's file system: 4 KiB writes
// at random aligned offsets of one block file, each followed by fsync, and
// agent-like file work (a file written in full, fsynced, then renamed over its
// path, or a path removed, each made durable by fsyncing its directory).
// Every operation whose fsync returned is appended to a ledger on the host's
// own disk, never on the volume, and only after that fsync returned: a ledger
// record is an acknowledged write, and the ledger is in acknowledgement order.
package stormguest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
)

// Record kinds.
const (
	KindBlock  = "block"  // 4 KiB at Off of BlockFile, sha256 SHA
	KindFile   = "file"   // Path now holds content with sha256 SHA
	KindDelete = "delete" // Path no longer exists
	KindFailed = "failed" // an operation that returned an error: its effect may or may not be there
	KindStuck  = "stuck"  // an operation that never returned: its effect may or may not be there
)

// BlockFile is the block writer's file, relative to the guest directory.
const BlockFile = "block.dat"

// BlockSize is the block writer's unit.
const BlockSize = 4096

// Record is one acknowledged operation. Start and Ack are host wall-clock
// nanoseconds (the same clock the storm driver records snapshot times on):
// Start just before the operation's first call, Ack just after its last
// fsync returned.
type Record struct {
	Kind  string `json:"k"`
	Path  string `json:"p,omitempty"`
	Off   int64  `json:"o,omitempty"`
	Len   int64  `json:"n,omitempty"`  // the block file's size, on its creation record
	Op    string `json:"op,omitempty"` // a failed or stuck record: the kind of operation it was
	SHA   string `json:"h,omitempty"`
	Start int64  `json:"s"`
	Ack   int64  `json:"a,omitempty"`
}

// Ledger appends records, one JSON line each, in the order they are given.
type Ledger struct {
	mu sync.Mutex
	w  *bufio.Writer
	c  io.Closer
}

// CreateLedger creates the ledger at path; it must not exist (a ledger is one
// guest run's record).
func CreateLedger(path string) (*Ledger, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	return &Ledger{w: bufio.NewWriter(f), c: f}, nil
}

// NewLedger is a ledger over w (tests).
func NewLedger(w io.Writer) *Ledger { return &Ledger{w: bufio.NewWriter(w)} }

// Append writes r and flushes it to the file (the host's page cache): a guest
// that exits after an acknowledgement keeps its record.
func (l *Ledger) Append(r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := l.w.Write(append(b, '\n')); err != nil {
		return err
	}
	return l.w.Flush()
}

// Close flushes and closes the ledger file.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.w.Flush()
	if l.c != nil {
		if cerr := l.c.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// ReadLedger reads every record of the ledger at path. A last line cut short
// (the guest killed mid-append) is dropped: it was never a whole record.
func ReadLedger(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			if peekEOF(sc) {
				break
			}
			return nil, fmt.Errorf("ledger %s line %d: %w", path, line, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// peekEOF reports whether the scanner has no further line.
func peekEOF(sc *bufio.Scanner) bool { return !sc.Scan() }
