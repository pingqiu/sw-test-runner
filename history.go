package testrunner

// The run history (runner spec S2): one JSONL file per run, a record per
// operation invocation, per completion and per observation. A fault is not a
// kind of its own: it is an operation of the module Runner (its apply and its
// restore each an invoke/complete pair), so one mechanism records everything. The
// checkers judge this file alone, after the run.
//
// One clock: every record is stamped by THIS process's monotonic clock when
// the runner invokes, sees a completion or observes. No host clock is an
// ordering fact, so any two records compare.
//
// Sequence numbers are assigned here, in file order, so the file has no gap.
// A completion names the invocation it ends and is refused for an unknown or
// already completed one; an invocation left open is the checkers' finding.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Record kinds.
const (
	HistoryInvoke   = "invoke"
	HistoryComplete = "complete"
	HistoryObserve  = "observe"
	HistoryEnd      = "end" // the last record, written when the run closes its history
)

// Outcomes of a completion.
const (
	OutcomeOK      = "ok"
	OutcomeRefused = "refused"
	OutcomeUnknown = "unknown"
	// OutcomeRefusedEffect is a refusal with a documented effect: the
	// product refused, and its page states what the refused call changed
	// anyway (the completion's result.effect names it).
	OutcomeRefusedEffect = "refused_effect"
)

// HistoryRecord is one line of the history file.
type HistoryRecord struct {
	Seq    uint64 `json:"seq"`
	Kind   string `json:"kind"`
	Of     uint64 `json:"of,omitempty"` // a completion: the seq of its invocation
	Client string `json:"client,omitempty"`
	// Actor, on an invocation: the actor that issued it, the declared
	// "actor" of the scenario step that ran it (the generator, the session,
	// the steady load). Absent: the step declared none.
	Actor  string         `json:"actor,omitempty"`
	Op     string         `json:"op,omitempty"`   // Module.Action of the model-to-code trace
	Verb   string         `json:"verb,omitempty"` // the operator verb (create, write, ...)
	Volume string         `json:"volume,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	MonoNs int64          `json:"mono_ns"` // this process's monotonic clock since the file opened
	// FromNs, on an observation: the clock (as MonoNs) when its reading
	// began. MonoNs stamps the record after the reading, so the reading lies
	// between FromNs and MonoNs. Absent: the record does not say.
	FromNs int64 `json:"from_mono_ns,omitempty"`
	// FromWallNs, on an observation: this runner's wall clock (Unix ns) when
	// its reading began, taken with FromNs. The reading's end in wall time is
	// FromWallNs + (MonoNs - FromNs): a product fact printed in wall time (a
	// lease expiry) is compared with it. Absent: the record does not say.
	FromWallNs int64          `json:"from_wall_ns,omitempty"`
	Outcome    string         `json:"outcome,omitempty"`
	Result     map[string]any `json:"result,omitempty"`
}

// History appends records to the run's history file.
type History struct {
	mu    sync.Mutex
	f     *os.File
	path  string
	start time.Time
	clock func() int64 // OpenHistoryClock's clock; nil: time since start
	next  uint64
	open  map[uint64]HistoryRecord
	// broken latches the first failed append: the file may end in a torn
	// line, so every later record is refused and the run fails to record.
	// A history with a hole never reaches a checker as if it were whole.
	broken error
	// onInvoke, when set (OnInvoke), is told of each invocation recorded.
	onInvoke func(HistoryRecord)
	// gate, when set (SetInvokeGate), is asked before each invocation is
	// stamped; okAt is each (volume, verb)'s latest ok completion stamp.
	gate InvokeGate
	okAt map[[2]string]int64
	// closed is closed by Close: a held invocation's wait ends with it.
	closed chan struct{}
	// guards are the named flags a driver keeps on this history (Guard):
	// owned by it, they end with it.
	guards map[string]*atomic.Int32
	// tokens are the named one-holder tokens a driver keeps on this
	// history (Token): owned by it, they end with it.
	tokens map[string]chan struct{}
	// Index recorded evidence by (volume, verb) so a driver need not reread
	// the whole history before an operation.
	completed    map[string]map[string]int64
	observations map[[2]string]HistoryRecord
}

// BaselineObservation returns the latest observation, if no operation on
// the volume may have changed it since the read began. The caller declares
// which verbs do not change what this observation measures.
func (h *History) BaselineObservation(volume, observer string, unchanged []string) (HistoryRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	read, ok := h.observations[[2]string{volume, observer}]
	if !ok {
		return HistoryRecord{}, false
	}
	started := read.FromNs
	if started == 0 {
		started = read.MonoNs
	}
	for verb, completedAt := range h.completed[volume] {
		if completedAt >= started && !slices.Contains(unchanged, verb) {
			return HistoryRecord{}, false
		}
	}
	for _, inv := range h.open {
		if inv.Volume == volume && !slices.Contains(unchanged, inv.Verb) {
			return HistoryRecord{}, false
		}
	}
	return read, true
}

// Guard is the history's own flag of that name, created on first use: a
// driver's "one operation at a time" guard lives in the History it guards,
// so nothing outside it keeps a History alive after it is closed and
// dropped.
func (h *History) Guard(name string) *atomic.Int32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.guards == nil {
		h.guards = map[string]*atomic.Int32{}
	}
	g := h.guards[name]
	if g == nil {
		g = new(atomic.Int32)
		h.guards[name] = g
	}
	return g
}

// Token is the history's own one-holder token of that name, created on
// first use: a buffered channel of one slot. Sending takes it (a select
// with ctx.Done() makes the wait cancellable), receiving gives it back.
// Like Guard it lives in the History, so nothing outside keeps a History
// alive after it is closed and dropped.
func (h *History) Token(name string) chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tokens == nil {
		h.tokens = map[string]chan struct{}{}
	}
	t := h.tokens[name]
	if t == nil {
		t = make(chan struct{}, 1)
		h.tokens[name] = t
	}
	return t
}

// OnInvoke sets f to be called with each invocation the history records,
// right after it is appended and outside the history's lock (nil: none). A
// driver uses it to time a fault from an operation's own invocation record,
// with no polling of the file.
func (h *History) OnInvoke(f func(HistoryRecord)) {
	h.mu.Lock()
	h.onInvoke = f
	h.mu.Unlock()
}

// InvokeGate decides, at an invocation, whether it is recorded now: called
// under the history's lock with the record and the clock stamp it would
// take now, and lastOK, the stamp of the latest ok completion of a verb on a
// volume (as the records carry it), it answers 0 to record it at that very
// stamp, or a wait. With a wait it may give an observation to append first
// (why the invocation waits); the wait is spent outside the lock and the
// gate is asked again. It must not call the history.
type InvokeGate func(r HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (wait time.Duration, note *HistoryRecord)

// SetInvokeGate sets the history's invocation gate (nil: none). A runner
// uses it for a product rule judged on the recorded stamps (a start's
// invocation relative to an earlier completion): the decision is taken on
// the stamp the invocation record then takes, after whatever the handler
// did before invoking.
func (h *History) SetInvokeGate(g InvokeGate) {
	h.mu.Lock()
	h.gate = g
	h.mu.Unlock()
}

// lastOKLocked is the stamp of the latest ok completion of verb on volume.
func (h *History) lastOKLocked(volume, verb string) (int64, bool) {
	t, ok := h.okAt[[2]string{volume, verb}]
	return t, ok
}

// OpenHistory creates the history file; an existing file is refused, so a
// run never appends to another run's history.
func OpenHistory(path string) (*History, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	return &History{f: f, path: path, start: time.Now(), next: 1, open: map[uint64]HistoryRecord{}, closed: make(chan struct{})}, nil
}

// OpenHistoryClock is OpenHistory with records stamped by clock (ns, never
// decreasing) instead of this process's monotonic clock: a dry run on a
// modeled clock records the times its model sees.
func OpenHistoryClock(path string, clock func() int64) (*History, error) {
	h, err := OpenHistory(path)
	if err != nil {
		return nil, err
	}
	h.clock = clock
	return h, nil
}

// stamp reads the history's clock.
func (h *History) stamp() int64 {
	if h.clock != nil {
		return h.clock()
	}
	return time.Since(h.start).Nanoseconds()
}

// HistoryFile is the history's name in a run bundle.
const HistoryFile = "history.jsonl"

// OpenHistory creates the run's history file in the bundle directory.
func (b *RunBundle) OpenHistory() (*History, error) {
	return OpenHistory(filepath.Join(b.Dir, HistoryFile))
}

// Path is the history file's path.
func (h *History) Path() string { return h.path }

// Now reads the history's clock, as a record's MonoNs would be stamped now.
func (h *History) Now() int64 { return h.stamp() }

// NextSeq is the seq the next record will take: the records appended
// between two reads of it are exactly those whose seq lies from the first
// up to (not including) the second, whatever the clock's resolution.
func (h *History) NextSeq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.next
}

// Invoke records the start of an operation and returns its seq.
//
// The callers' rule: record the invocation BEFORE the command is issued, and
// the completion (Complete) AFTER its answer, or the runner's own deadline,
// is in hand. An action that records both after the fact turns every
// concurrent history into a sequential one, and the checkers would judge an
// order that never happened.
func (h *History) Invoke(r HistoryRecord) (uint64, error) {
	return h.InvokeCtx(context.Background(), r)
}

// InvokeCtx is Invoke for a caller with a context: an invocation the gate
// holds (SetInvokeGate) waits no longer than ctx. Ended by ctx, it answers
// ctx's error and records no invocation; the gate's note recorded when the
// hold began stays (it records the hold), followed by an observation of the
// same client, verb and volume saying the invocation was given up (given_up) and why.
// Ended by Close, it answers an error and records nothing.
// ctx is read under the history's lock immediately before the append, held
// or not: a caller whose ctx has ended gets its error and no record.
func (h *History) InvokeCtx(ctx context.Context, r HistoryRecord) (uint64, error) {
	if r.Op == "" || r.Verb == "" {
		return 0, errors.New("history: an invocation names its op and verb")
	}
	h.mu.Lock()
	r.Kind, r.Of, r.Outcome, r.Result = HistoryInvoke, 0, "", nil
	stamp := h.stamp()
	var held *HistoryRecord // the last hold's note, if the gate held this invocation
	// givenUp, under the lock: records that the held invocation was given up
	// (nothing more once the history is closed) and answers why.
	givenUp := func(err error) error {
		if held != nil && h.f != nil {
			if aerr := h.appendLocked(&HistoryRecord{Kind: HistoryObserve, Client: held.Client, Verb: held.Verb, Volume: held.Volume,
				Result: map[string]any{"given_up": true, "why": err.Error(), "op": r.Op, "verb": r.Verb}}); aerr != nil {
				return errors.Join(err, aerr)
			}
		}
		return err
	}
	for h.gate != nil {
		wait, note := h.gate(r, stamp, h.lastOKLocked)
		if wait <= 0 {
			break
		}
		if note != nil {
			note.Kind, note.Of, note.Outcome = HistoryObserve, 0, ""
			if err := h.appendLocked(note); err != nil {
				h.mu.Unlock()
				return 0, err
			}
			held = note
		}
		closed := h.closed
		h.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			h.mu.Lock()
			err := givenUp(ctx.Err())
			h.mu.Unlock()
			return 0, err
		case <-closed:
			t.Stop()
			return 0, errors.New("history: closed while an invocation was held")
		}
		h.mu.Lock()
		stamp = h.stamp()
	}
	// The context is read under the lock immediately before the append: a
	// cancel that lands after a hold's timer fired, or while the gate was
	// asked again, ends the invocation unrecorded.
	if err := ctx.Err(); err != nil {
		err = givenUp(err)
		h.mu.Unlock()
		return 0, err
	}
	if err := h.appendAtLocked(&r, stamp); err != nil {
		h.mu.Unlock()
		return 0, err
	}
	h.open[r.Seq] = r
	f := h.onInvoke
	h.mu.Unlock()
	if f != nil {
		f(r)
	}
	return r.Seq, nil
}

// InvocationStamp returns the history clock stamp of a still-open invocation.
func (h *History) InvocationStamp(seq uint64) (int64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.open[seq]
	return r.MonoNs, ok
}

// Complete records the end of invocation of with its outcome and result.
func (h *History) Complete(of uint64, outcome string, result map[string]any) error {
	if outcome != OutcomeOK && outcome != OutcomeRefused && outcome != OutcomeRefusedEffect && outcome != OutcomeUnknown {
		return fmt.Errorf("history: outcome %q", outcome)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	inv, ok := h.open[of]
	if !ok {
		return fmt.Errorf("history: no open invocation %d", of)
	}
	r := HistoryRecord{Kind: HistoryComplete, Of: of, Client: inv.Client, Op: inv.Op, Verb: inv.Verb, Volume: inv.Volume, Outcome: outcome, Result: result}
	if err := h.appendLocked(&r); err != nil {
		return err
	}
	delete(h.open, of)
	if outcome == OutcomeOK && r.Volume != "" {
		if h.okAt == nil {
			h.okAt = map[[2]string]int64{}
		}
		h.okAt[[2]string{r.Volume, r.Verb}] = r.MonoNs
	}
	return nil
}

// Observe records an observation (HEAD, the authority line, a listing). An
// observation decides nothing; the checkers read it.
func (h *History) Observe(kind string, r HistoryRecord) error {
	if kind != HistoryObserve {
		return fmt.Errorf("history: kind %q is not an observation", kind)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r.Kind, r.Of, r.Outcome = kind, 0, ""
	return h.appendLocked(&r)
}

// Open reports the invocations not completed yet.
func (h *History) Open() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.open)
}

// Close closes the file. Open invocations stay open in the file: C0 reports
// them.
//
// Close first appends the end record, the evidence that the history is the
// whole run: a file that stops without it (a crashed runner, a truncated
// copy) is incomplete, and no checker passes it. A latched history gets no end
// record.
func (h *History) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.f == nil {
		return nil
	}
	var endErr error
	if h.broken == nil {
		endErr = h.appendLocked(&HistoryRecord{Kind: HistoryEnd, Result: map[string]any{"open_invocations": len(h.open)}})
	}
	err := h.f.Close()
	h.f = nil
	if h.closed != nil {
		close(h.closed)
	}
	return errors.Join(endErr, err)
}

// appendLocked stamps seq and the clock, writes one line and syncs it. Any
// write or sync failure latches the history broken.
func (h *History) appendLocked(r *HistoryRecord) error {
	return h.appendAtLocked(r, h.stamp())
}

// appendAtLocked is appendLocked with the clock stamp read by the caller
// under the same lock (no record comes between, so the stamps stay in seq
// order): an invocation is stamped where its gate decided.
func (h *History) appendAtLocked(r *HistoryRecord, stamp int64) error {
	if h.broken != nil {
		return fmt.Errorf("history: failed to record earlier, refusing every later record: %w", h.broken)
	}
	if h.f == nil {
		return errors.New("history: closed")
	}
	r.Seq, r.MonoNs = h.next, stamp
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("history: %w", err) // nothing was written; the file is whole
	}
	if _, err := h.f.Write(append(b, '\n')); err != nil {
		h.broken = fmt.Errorf("write of seq %d: %w", r.Seq, err)
		return fmt.Errorf("history: %w", h.broken)
	}
	if err := h.f.Sync(); err != nil {
		h.broken = fmt.Errorf("sync of seq %d: %w", r.Seq, err)
		return fmt.Errorf("history: %w", h.broken)
	}
	h.next++
	if r.Volume != "" {
		key := [2]string{r.Volume, r.Verb}
		switch {
		case r.Kind == HistoryComplete && r.Outcome != OutcomeRefused:
			if h.completed == nil {
				h.completed = make(map[string]map[string]int64)
			}
			if h.completed[r.Volume] == nil {
				h.completed[r.Volume] = make(map[string]int64)
			}
			h.completed[r.Volume][r.Verb] = r.MonoNs
		case r.Kind == HistoryObserve:
			if h.observations == nil {
				h.observations = make(map[[2]string]HistoryRecord)
			}
			h.observations[key] = *r
		}
	}
	return nil
}
