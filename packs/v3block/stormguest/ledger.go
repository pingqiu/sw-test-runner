// Package stormguest is the storm's guest workload on one mounted volume and
// the check of what it acknowledged.
//
// The guest does two kinds of work on its volume's file system: 4 KiB writes
// at random aligned offsets of one block file, each followed by fsync, and
// agent-like file work (a file written in full, fsynced, then renamed over its
// path, or a path removed, each made durable by fsyncing its directory).
//
// Every operation is recorded twice in a ledger on the host's own disk (never
// on the tested file system): an intent (KindBegin) before its first call, and
// its acknowledgement (KindBlock, KindFile, KindDelete) only after its last
// fsync returned, or KindFailed when it returned an error. An intent with
// neither (the guest killed mid-operation) is a write that may or may not have
// landed. The ledger is in order: each operation's records follow its intent.
//
// The guest's supervisor ends the ledger with KindEnd once the guest's process
// is reaped (no guest can append after it): only a ledger with its end record
// is the guest's final state.
package stormguest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
)

// Record kinds.
const (
	KindCreate = "create" // the block file created at Len zero bytes (the first record)
	KindBegin  = "begin"  // an operation's intent: Op, Path, Off and the SHA it writes
	KindBlock  = "block"  // acknowledged: 4 KiB at Off of BlockFile holds SHA
	KindFile   = "file"   // acknowledged: Path holds content with SHA
	KindDelete = "delete" // acknowledged: Path no longer exists
	KindFailed = "failed" // the operation returned an error: its effect may or may not be there
	KindEnd    = "end"    // the guest's process was reaped (its supervisor's last record): Op EndExited or EndKilled
)

// How the guest's process ended, on its end record.
const (
	EndExited = "exited" // it exited by itself
	EndKilled = "killed" // its supervisor killed it past its bound
)

// BlockFile is the block writer's file, relative to the guest directory.
const BlockFile = "block.dat"

// BlockSize is the block writer's unit.
const BlockSize = 4096

// Record is one ledger line. Start and Ack are host wall-clock nanoseconds
// (the clock the storm driver takes snapshot windows on): Start just before
// the operation's first call, Ack just after its last fsync returned. ID ties
// an operation's intent to its outcome.
type Record struct {
	Kind  string `json:"k"`
	ID    int64  `json:"id,omitempty"`
	Op    string `json:"op,omitempty"` // a begin's operation: block, file or delete; an end's EndExited or EndKilled
	Path  string `json:"p,omitempty"`
	Off   int64  `json:"o,omitempty"`
	Len   int64  `json:"n,omitempty"` // the block file's size, on its create record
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

// OpenLedger opens the ledger at path for appending; it must exist (the
// guest's supervisor creates it, empty, and owns it after the guest).
func OpenLedger(path string) (*Ledger, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, err
	}
	return &Ledger{w: bufio.NewWriter(f), c: f}, nil
}

// NewLedger is a ledger over w (tests).
func NewLedger(w io.Writer) *Ledger { return &Ledger{w: bufio.NewWriter(w)} }

// Append writes r and flushes it to the file (the host's page cache): a guest
// killed after an append keeps its record.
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

// endTail bounds how far back EndLedger looks for the last complete line (a
// record is far shorter).
const endTail = 64 << 10

// EndLedger ends the ledger at path once its writer's process is reaped: an
// unterminated last line (the guest killed mid-append) is cut off, so the
// complete records before it stay readable, then the end record is appended
// and the file synced. Only the supervisor calls it, and only after the reap.
func EndLedger(path, how string, now int64) error {
	if how != EndExited && how != EndKilled {
		return fmt.Errorf("end %q", how)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	from := size - endTail
	if from < 0 {
		from = 0
	}
	tail := make([]byte, size-from)
	if _, err := f.ReadAt(tail, from); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	keep := size
	if len(tail) > 0 && tail[len(tail)-1] != '\n' {
		i := bytes.LastIndexByte(tail, '\n')
		if i < 0 && from > 0 {
			return fmt.Errorf("no complete line in the last %d bytes", endTail)
		}
		keep = from + int64(i) + 1
		if err := f.Truncate(keep); err != nil {
			return err
		}
	}
	b, err := json.Marshal(Record{Kind: KindEnd, Op: how, Start: now})
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(append(b, '\n'), keep); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

var hexSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseLedger reads and checks a ledger's bytes. Only a last line without its
// newline (the guest killed mid-append) is dropped; any complete line that is
// not exactly one valid record, in order, is an error: a ledger whose
// evidence cannot be read whole judges nothing.
func ParseLedger(b []byte) ([]Record, error) {
	if i := bytes.LastIndexByte(b, '\n'); i < len(b)-1 {
		b = b[:i+1] // an unterminated tail
	}
	var out []Record
	if len(b) == 0 {
		return out, nil
	}
	st := ledgerState{open: map[int64]Record{}, seen: map[int64]bool{}}
	for n, line := range bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n")) {
		var r Record
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		var more json.RawMessage
		if err := dec.Decode(&more); err != io.EOF {
			return nil, fmt.Errorf("line %d: more than one record (%v)", n+1, err)
		}
		if err := st.check(r, n == 0); err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// ReadLedger reads and checks the ledger at path (ParseLedger).
func ReadLedger(path string) ([]Record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	recs, err := ParseLedger(b)
	if err != nil {
		return nil, fmt.Errorf("ledger %s: %w", path, err)
	}
	return recs, nil
}

// Ended is whether the ledger ends with its supervisor's end record: the
// guest's process is reaped, and nothing more can be appended.
func Ended(recs []Record) bool { return len(recs) > 0 && recs[len(recs)-1].Kind == KindEnd }

// validPath is a clean relative path inside the guest's directory.
func validPath(p string) bool {
	return p != "" && p != "." && !path.IsAbs(p) && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../")
}

// ledgerState is what a ledger's records so far fix for the next one.
type ledgerState struct {
	create Record           // the create record: the block file's size
	open   map[int64]Record // begins not yet acknowledged or failed
	seen   map[int64]bool   // every begin's ID: an ID names one operation in the whole ledger
	ended  bool             // the end record was read: nothing may follow it
}

// check checks one record against its kind's shape and the records before
// it, and takes it into the state.
func (st *ledgerState) check(r Record, first bool) error {
	if st.ended {
		return fmt.Errorf("%s after the end record", r.Kind)
	}
	if r.Start <= 0 {
		return fmt.Errorf("%s: start %d", r.Kind, r.Start)
	}
	if first != (r.Kind == KindCreate) {
		return fmt.Errorf("the first record, and only it, is the create record (got %q)", r.Kind)
	}
	switch r.Kind {
	case KindCreate:
		if r.Path != BlockFile || r.Len <= 0 || r.Len%BlockSize != 0 || r.Len > MaxBlockBytes || !hexSHA.MatchString(r.SHA) || r.Ack < r.Start || r.ID != 0 || r.Op != "" || r.Off != 0 {
			return fmt.Errorf("create: %+v", r)
		}
		st.create = r
	case KindBegin:
		if r.ID <= 0 || r.Ack != 0 || r.Len != 0 || !validPath(r.Path) {
			return fmt.Errorf("begin: %+v", r)
		}
		if st.seen[r.ID] {
			return fmt.Errorf("begin %d: the ID names an earlier operation", r.ID)
		}
		switch r.Op {
		case KindBlock:
			if r.Path != BlockFile || r.Off < 0 || r.Off%BlockSize != 0 || r.Off > st.create.Len-BlockSize || !hexSHA.MatchString(r.SHA) {
				return fmt.Errorf("begin block: %+v (the block file is %d bytes)", r, st.create.Len)
			}
		case KindFile:
			if r.Path == BlockFile || r.Off != 0 || !hexSHA.MatchString(r.SHA) {
				return fmt.Errorf("begin file: %+v", r)
			}
		case KindDelete:
			if r.Path == BlockFile || r.Off != 0 || r.SHA != "" {
				return fmt.Errorf("begin delete: %+v", r)
			}
		default:
			return fmt.Errorf("begin: operation %q", r.Op)
		}
		st.open[r.ID], st.seen[r.ID] = r, true
	case KindBlock, KindFile, KindDelete, KindFailed:
		b, ok := st.open[r.ID]
		if !ok {
			return fmt.Errorf("%s %d without its open begin", r.Kind, r.ID)
		}
		if r.Op != "" || r.Len != 0 || r.Path != b.Path || r.Off != b.Off || r.SHA != b.SHA || r.Start != b.Start || (r.Kind != KindFailed && r.Kind != b.Op) {
			return fmt.Errorf("%s %d does not match its begin %+v", r.Kind, r.ID, b)
		}
		if (r.Kind == KindFailed) != (r.Ack == 0) || (r.Kind != KindFailed && r.Ack < r.Start) {
			return fmt.Errorf("%s %d: acknowledgement %d, start %d", r.Kind, r.ID, r.Ack, r.Start)
		}
		delete(st.open, r.ID)
	case KindEnd:
		if r.ID != 0 || r.Path != "" || (r.Op != EndExited && r.Op != EndKilled) || r.SHA != "" || r.Ack != 0 || r.Off != 0 || r.Len != 0 {
			return fmt.Errorf("end: %+v", r)
		}
		st.ended = true
	default:
		return fmt.Errorf("unknown record kind %q", r.Kind)
	}
	return nil
}
