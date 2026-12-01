package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// The history is one JSON object per line, appended by every invocation of
// the driver (one per phase). Its kinds ("k"):
//
//	run    one per invocation: the flags, the product module's version
//	env    the environment before and after a phase (sources read, never guessed)
//	inv    an operation invoked: op, phase, point, n, c, variant, t_ns
//	cpl    the same operation completed (same inv and id): outcome, reason,
//	       dur_ns, its product sub-calls (sub), the error text
//	hist   an exact-count histogram of one op's durations over a whole fill step
//	sum    a phase's summary of one (op, variant, c): count, ok, refused,
//	       unknown and p50, p99, p99.9 from the raw cpl samples it names
//	rate   progress of a long operation: done so far at t_ns
//	count  the resume count of one volume, by listing
//	step   a fill step's totals
//
// A summary is derived from the raw records; m1-table.py recomputes every
// percentile from the cpl records and never takes a summary's word for it.
type history struct {
	mu  sync.Mutex
	w   *bufio.Writer
	f   io.Closer
	inv int64 // this invocation's id: its start, unix ns
	seq atomic.Int64
	err error
}

func openHistory(path string) (*history, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return newHistory(f, f), nil
}

func newHistory(w io.Writer, c io.Closer) *history {
	// the invocation id: its start in ns, its low 16 bits random, so two
	// invocations started within the clock's resolution never share one
	var b [2]byte
	_, _ = rand.Read(b[:])
	inv := time.Now().UnixNano()&^0xffff | int64(b[0])<<8 | int64(b[1])
	return &history{w: bufio.NewWriterSize(w, 1<<20), f: c, inv: inv}
}

// put writes one record; the first write error is kept and returned by close.
func (h *history) put(r any) {
	b, err := json.Marshal(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		_, err = h.w.Write(append(b, '\n'))
	}
	if err != nil && h.err == nil {
		h.err = fmt.Errorf("history: %w", err)
	}
}

func (h *history) flush() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.w.Flush(); err != nil && h.err == nil {
		h.err = err
	}
	return h.err
}

func (h *history) close() error {
	err := h.flush()
	if h.f != nil {
		if cerr := h.f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}
	return err
}

func (h *history) nextID() int64 { return h.seq.Add(1) }

// opKey names what one operation is measured as.
type opKey struct {
	Op      string `json:"op"`
	Phase   string `json:"phase"`
	Point   string `json:"point"`
	N       int64  `json:"n"`
	C       int    `json:"c"`
	Variant string `json:"variant,omitempty"`
}

type invRec struct {
	K   string `json:"k"`
	Inv int64  `json:"inv"`
	ID  int64  `json:"id"`
	opKey
	Volume    string `json:"volume,omitempty"`
	Key       string `json:"key,omitempty"`
	Authority string `json:"authority,omitempty"` // a delete's: the stand-in when there is no master
	T         int64  `json:"t_ns"`
}

type subRec struct {
	M  string `json:"m"`
	Ns int64  `json:"ns"`
	O  string `json:"o"`
	R  string `json:"r,omitempty"`
}

type cplRec struct {
	K   string `json:"k"`
	Inv int64  `json:"inv"`
	ID  int64  `json:"id"`
	opKey
	Volume    string   `json:"volume,omitempty"`
	Outcome   string   `json:"outcome"`
	Reason    string   `json:"reason,omitempty"`
	Dur       int64    `json:"dur_ns"`
	T         int64    `json:"t_ns"`
	Sub       []subRec `json:"sub,omitempty"`
	Expect    string   `json:"expect,omitempty"`
	Violation bool     `json:"violation,omitempty"`
	Gen       uint64   `json:"gen,omitempty"`
	Entries   int      `json:"entries,omitempty"`
	Pages     int      `json:"pages,omitempty"`
	Err       string   `json:"err,omitempty"`
}

type sumRec struct {
	K   string `json:"k"`
	Inv int64  `json:"inv"`
	opKey
	Field      string `json:"field"`
	Outcome    string `json:"outcome"` // the samples' outcome (the operation's, or for a sub-call field the call's own)
	Count      int64  `json:"count"`
	OK         int64  `json:"ok"`
	Refused    int64  `json:"refused"`
	Unknown    int64  `json:"unknown"`
	Violations int64  `json:"violations"`
	P50        *int64 `json:"p50_ns"`
	P99        *int64 `json:"p99_ns"`
	P999       *int64 `json:"p999_ns"`
	WallNs     int64  `json:"wall_ns"`
	Source     string `json:"source"`
}

type histRec struct {
	K   string `json:"k"`
	Inv int64  `json:"inv"`
	opKey
	Field   string           `json:"field"`
	Count   int64            `json:"count"`
	Buckets [][3]int64       `json:"buckets"` // [lo, hi) and the exact count in it
	Out     map[string]int64 `json:"outcomes"`
}

type rateRec struct {
	K   string `json:"k"`
	Inv int64  `json:"inv"`
	opKey
	Done  int64 `json:"done"`
	Total int64 `json:"total,omitempty"`
	T     int64 `json:"t_ns"`
}

type countRec struct {
	K       string `json:"k"`
	Inv     int64  `json:"inv"`
	Volume  string `json:"volume"`
	When    string `json:"when"` // before (the resume) | after (the step's occupancy)
	Present int64  `json:"present"`
	Shards  int    `json:"shards"`
	Pages   int    `json:"pages"`
	Dur     int64  `json:"dur_ns"`
}

type stepRec struct {
	K         string `json:"k"`
	Inv       int64  `json:"inv"`
	Point     string `json:"point"`
	Target    int64  `json:"target"`
	Present   int64  `json:"present"`
	Attempted int64  `json:"attempted"`
	OK        int64  `json:"ok"`
	Refused   int64  `json:"refused"`
	Unknown   int64  `json:"unknown"`
	C         int    `json:"c"`
	WallNs    int64  `json:"wall_ns"`
	// PresentAfter is the occupancy of the target after the step, counted by
	// listing as the resume counts; Established that it is the whole target.
	PresentAfter int64 `json:"present_after"`
	Established  bool  `json:"established"`
}
