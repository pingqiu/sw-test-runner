// Package v3renewcore is v3renew's logic that needs no product package: its
// records, the recorder, the fence attribution, the run's lifecycle and its
// exit status. It is a normal runner package (tested here); the scenario's
// build copies this file beside v3renew/main.go into the product checkout,
// with its package line rewritten to "package main", so the renewer runs this
// exact code.
package v3renewcore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// Record is one line of the renewer's records file. Times are the renewer
// host's wall clock in ns.
type Record struct {
	Op           string `json:"op"`
	Volume       string `json:"volume,omitempty"`
	Server       string `json:"server,omitempty"`
	Replica      string `json:"replica,omitempty"`
	Epoch        uint64 `json:"epoch,omitempty"`
	StartNs      int64  `json:"start_ns,omitempty"`
	EndNs        int64  `json:"end_ns,omitempty"`
	Code         string `json:"code"`                   // "ok", a typed refusal code, or "" (untyped)
	GrpcCode     string `json:"grpc_code,omitempty"`    // the call's status code
	RefusalKind  string `json:"refusal_kind,omitempty"` // the WorkspaceLeaseRefusal detail's kind, when present
	RetryAfterNs int64  `json:"retry_after_ns,omitempty"`
	ValidForNs   int64  `json:"valid_for_ns,omitempty"`
	Error        string `json:"error,omitempty"`
	Cause        string `json:"cause,omitempty"`
	Declared     bool   `json:"declared,omitempty"` // a fence the renewer's own stop caused
	Count        int    `json:"count,omitempty"`    // start: the synthetic volumes of this run
}

// ShutdownCause is the product guard's own fence cause when its Run's context
// ends (core/host/volume/workspace_lease.go:480 at product e974f966). The
// guard keeps the first cause it latched, so a real fence (an expiry, a
// revocation, a bad reply) that latched before the stop keeps its own cause.
const ShutdownCause = "shutdown requested (context cancelled)"

// Declared attributes a fence from the guard's latched cause alone, never
// from the context's state when Run returned: only the guard's own shutdown
// cause is the renewer's stop. Anything else, or no cause, is a real fence.
func Declared(cause string) bool { return cause == ShutdownCause }

// ErrRecordOverload is a full record queue: a record was dropped rather than
// delay the caller (a guard's renewal path). The measurement is not whole.
var ErrRecordOverload = errors.New("record queue full: records dropped, the measurement is not whole")

// Recorder writes records off the callers' timing path: Put never blocks (a
// full queue drops the record and latches ErrRecordOverload), one writer
// goroutine encodes and writes, and Close drains, flushes and closes, then
// answers the first failure: a dropped record, a write, a flush or a close.
type Recorder struct {
	ch      chan Record
	done    chan struct{}
	mu      sync.RWMutex // Put holds it shared for its non-blocking send; Close exclusively to close ch
	closed  bool
	dropped atomic.Int64
	errMu   sync.Mutex
	err     error
	bw      *bufio.Writer
	c       io.Closer
}

// NewRecorder starts the writer on w with a queue of capacity records.
func NewRecorder(w io.WriteCloser, capacity int) *Recorder {
	r := &Recorder{ch: make(chan Record, capacity), done: make(chan struct{}), bw: bufio.NewWriter(w), c: w}
	go r.write()
	return r
}

func (r *Recorder) latch(err error) {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	if r.err == nil {
		r.err = err
	}
}

func (r *Recorder) write() {
	defer close(r.done)
	for rec := range r.ch {
		b, err := json.Marshal(rec)
		if err == nil {
			_, err = r.bw.Write(append(b, '\n'))
		}
		if err == nil && len(r.ch) == 0 {
			err = r.bw.Flush()
		}
		if err != nil {
			r.latch(fmt.Errorf("records: %w", err))
		}
	}
}

// Put queues rec without blocking. After Close, or with the queue full, the
// record is dropped and counted.
func (r *Recorder) Put(rec Record) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		r.dropped.Add(1)
		return
	}
	select {
	case r.ch <- rec:
	default:
		r.dropped.Add(1)
	}
}

// Close stops accepting, drains the queue, flushes and closes the sink, and
// answers the first failure (nil only when every record was written whole).
func (r *Recorder) Close() error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
	r.mu.Unlock()
	<-r.done
	if err := r.bw.Flush(); err != nil {
		r.latch(fmt.Errorf("records: final flush: %w", err))
	}
	if err := r.c.Close(); err != nil {
		r.latch(fmt.Errorf("records: close: %w", err))
	}
	if n := r.dropped.Load(); n > 0 {
		r.latch(fmt.Errorf("%w (%d)", ErrRecordOverload, n))
	}
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.err
}

// Setup counts the holders that never reached their guard (a dial, an
// assignment or a guard construction failure): any one means the requested
// load was not run, and the process exits nonzero.
type Setup struct{ n atomic.Int64 }

func (s *Setup) Failed()      { s.n.Add(1) }
func (s *Setup) Count() int64 { return s.n.Load() }

// EndedEarly is the stop record's note when every producer ended before the
// stop. It is not an error by itself: holders whose guards fenced (a real
// lapse) end, and the records show it for the judge (R1); holders that never
// reached their guard are setup failures, which do fail the run.
const EndedEarly = "every producer ended before the stop"

// Run is the renewer's lifecycle. The start record; the producers, each
// registered in wg by spawn before it starts, all on ctx; the stop trigger
// (or every producer ending first, ErrEndedEarly); the stop record, queued
// BEFORE ctx is cancelled, so every fence the stop causes is recorded after
// it; then the cancel, the join of every producer, and only then the
// recorder's close. The error is the first of: a setup failure, the
// recorder's (an early end is noted in the stop record, not an error).
func Run(trigger <-chan struct{}, rec *Recorder, count int, now func() int64, setup *Setup, spawn func(ctx context.Context, wg *sync.WaitGroup)) error {
	rec.Put(Record{Op: "start", StartNs: now(), Code: "ok", Count: count})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	spawn(ctx, &wg)
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	stop := Record{Op: "stop", Code: "ok"}
	select {
	case <-trigger:
	case <-all:
		stop.Error = EndedEarly
	}
	stop.StartNs = now()
	rec.Put(stop)
	cancel()
	<-all
	var first error
	if setup.Count() > 0 {
		first = fmt.Errorf("%d holders failed their setup: the requested load was not run", setup.Count())
	}
	if err := rec.Close(); err != nil && first == nil {
		first = err
	}
	return first
}

// ExitCode: 0 for a whole, clean run; 1 otherwise.
func ExitCode(err error) int {
	if err != nil {
		return 1
	}
	return 0
}
