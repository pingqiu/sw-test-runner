package v3renewcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sink is an in-memory records file. A gated sink signals each Write's entry
// (entered) and holds it until gate closes; writes or the close can fail.
type sink struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	gate     chan struct{}
	entered  chan struct{}
	writeErr error
	closeErr error
	closed   bool
}

func (s *sink) Write(p []byte) (int, error) {
	if s.gate != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		<-s.gate
	}
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.closeErr
}

func (s *sink) records(t *testing.T) []Record {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, l := range strings.Split(strings.TrimSpace(s.buf.String()), "\n") {
		if l == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("record %q: %v", l, err)
		}
		out = append(out, r)
	}
	return out
}

var clock atomic.Int64

func tick() int64 { return clock.Add(1) }

// within fails the test if f does not finish in d.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %s", what, d)
	}
}

// A real fence that latched first keeps its own cause when the stop arrives
// second; both of the product guard's own-shutdown causes are the stop's.
func TestDeclaredReadsTheLatchedCauseNotTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	expiry := "lease expired at 2026-12-07T15:00:00Z without a successful renewal" // latched first
	cancel()                                                                       // the stop arrives second
	if ctx.Err() == nil {
		t.Fatal("setup: the context should be cancelled")
	}
	for cause, want := range map[string]bool{
		expiry:                  false,
		"revoked by the master": false,
		"renewal reply arrived after the lease deadline (renewal took 2.1s)": false,
		"":                    false,
		ShutdownCause:         true,
		ShutdownInFlightCause: true, // a renewal reply racing the cancel
	} {
		if Declared(cause) != want {
			t.Errorf("Declared(%q) = %v, want %v", cause, !want, want)
		}
	}
}

// With the writer witnessed inside a held Write (so the queue no longer
// drains), filling the queue past its capacity drops: Put returns at once
// each time, and Close answers the overload once the sink is released.
func TestPutNeverBlocksOnAStalledSink(t *testing.T) {
	const capacity = 4
	s := &sink{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	r := NewRecorder(s, capacity)
	var once sync.Once
	release := func() { once.Do(func() { close(s.gate) }) }
	t.Cleanup(release)
	r.Put(Record{Op: "renew", Volume: "first"})
	select {
	case <-s.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never entered the sink's Write")
	}
	within(t, 5*time.Second, "Put on a full queue", func() {
		for i := 0; i < capacity+1; i++ {
			r.Put(Record{Op: "renew", Volume: "s0001"})
		}
	})
	release()
	if err := r.Close(); !errors.Is(err, ErrRecordOverload) {
		t.Fatalf("Close after capacity+1 records behind a held write: %v; want ErrRecordOverload", err)
	}
}

func TestAFailingSinkFailsTheRun(t *testing.T) {
	for name, s := range map[string]*sink{
		"write": {writeErr: errors.New("disk full")},
		"close": {closeErr: errors.New("close failed")},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRecorder(s, 16)
			r.Put(Record{Op: "renew", Code: "ok"})
			if err := r.Close(); err == nil {
				t.Fatalf("a %s failure answered nil: evidence lost with a clean exit", name)
			}
		})
	}
}

// Every producer is witnessed at its hold after the cancel before Run is
// asserted not to have returned: a Run that closed the records without
// joining them would have returned there. Release and settlement are
// registered before launch, so a failed assertion never strands a producer.
func TestStopPrecedesShutdownFencesAndEveryProducerIsJoined(t *testing.T) {
	const holders = 3
	s := &sink{}
	r := NewRecorder(s, 64)
	trigger, release := make(chan struct{}), make(chan struct{})
	held := make(chan struct{}, holders)
	returned := make(chan error, 1)
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	var result error
	settled := make(chan struct{})
	t.Cleanup(func() {
		letGo()
		select {
		case <-settled:
		case <-time.After(10 * time.Second):
			t.Error("Run did not settle after the release")
		}
	})
	go func() {
		defer close(settled)
		returned <- Run(trigger, r, holders, tick, &Setup{}, func(ctx context.Context, wg *sync.WaitGroup) {
			for i := 0; i < holders; i++ {
				wg.Add(2) // a holder and its heartbeat
				go func() {
					defer wg.Done()
					<-ctx.Done()
					held <- struct{}{} // at the hold, after the cancel
					<-release
					r.Put(Record{Op: "fence", Volume: "s000x", Cause: ShutdownCause, Declared: Declared(ShutdownCause)})
				}()
				go func() { defer wg.Done(); <-ctx.Done() }()
			}
		})
	}()
	close(trigger)
	for i := 0; i < holders; i++ {
		select {
		case <-held:
		case <-time.After(10 * time.Second):
			t.Fatalf("%d of %d producers reached their hold after the cancel", i, holders)
		}
	}
	select {
	case err := <-returned:
		t.Fatalf("Run returned (%v) with every producer held: the records closed before the join", err)
	default:
	}
	letGo()
	within(t, 10*time.Second, "Run after the release", func() { result = <-returned })
	if result != nil {
		t.Fatal(result)
	}
	recs := s.records(t)
	if len(recs) != 2+holders || recs[0].Op != "start" || recs[1].Op != "stop" {
		t.Fatalf("records %+v: want start, stop, then %d fences", recs, holders)
	}
	for _, f := range recs[2:] {
		if f.Op != "fence" || !f.Declared {
			t.Fatalf("after the stop: %+v; want declared fences only", f)
		}
	}
	if !s.closed {
		t.Fatal("the records were not closed")
	}
}

func TestEveryProducerEndingBeforeTheStopIsNoted(t *testing.T) {
	s := &sink{}
	err := Run(make(chan struct{}), NewRecorder(s, 16), 2, tick, &Setup{}, func(ctx context.Context, wg *sync.WaitGroup) {
		wg.Add(1)
		go wg.Done() // a holder whose guard fenced and returned
	})
	if err != nil {
		t.Fatalf("holders ended by their guards' fences: %v; want nil (the records carry the lapse)", err)
	}
	if recs := s.records(t); len(recs) != 2 || recs[1].Op != "stop" || recs[1].Error != EndedEarly {
		t.Fatalf("records %+v: want the stop record naming the early end", recs)
	}
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// steps is a holder whose assignment and guard are scripted.
func steps(v string, assign func(ctx context.Context) (uint64, error), guard func(ctx context.Context, epoch uint64) (string, error, error)) HolderSteps {
	return HolderSteps{Volume: v, Server: "syn-" + v,
		Dial:       func() (io.Closer, error) { return nopCloser{}, nil },
		Heartbeats: func(ctx context.Context) { <-ctx.Done() },
		Assign:     assign, Guard: guard}
}

// The integration path through StartHolder and Run: the stop arrives while
// the holder still waits for its first assignment. No guard ran and the
// requested load never started for it: a setup failure, exit 1, never 0.
func TestStopDuringTheAssignmentWaitIsASetupFailure(t *testing.T) {
	trigger := make(chan struct{})
	s := &sink{}
	r := NewRecorder(s, 16)
	setup := &Setup{}
	waiting := make(chan struct{})
	var err error
	within(t, 10*time.Second, "Run", func() {
		go func() { <-waiting; close(trigger) }()
		err = Run(trigger, r, 1, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) {
			StartHolder(ctx, wg, steps("s0001",
				func(ctx context.Context) (uint64, error) { close(waiting); <-ctx.Done(); return 0, ctx.Err() },
				func(context.Context, uint64) (string, error, error) { t.Error("a guard ran"); return "", nil, nil }),
				r, setup, tick)
		})
	})
	if err == nil || ExitCode(err) != 1 || setup.Count() != 1 {
		t.Fatalf("stop during the assignment wait: err %v exit %d setup failures %d; want an error, exit 1, 1 failure", err, ExitCode(err), setup.Count())
	}
	found := false
	for _, x := range s.records(t) {
		if x.Op == "setup_error" && strings.Contains(x.Error, "before its first assignment") {
			found = true
		}
	}
	if !found {
		t.Fatalf("records %+v: want a setup_error naming the stop before the first assignment", s.records(t))
	}
}

// A holder whose guard ran records its assignment and its fence, attributed
// from the guard's latched cause; the run is whole (exit 0).
func TestAHolderWhoseGuardRanRecordsItsFence(t *testing.T) {
	trigger := make(chan struct{})
	s := &sink{}
	setup := &Setup{}
	r := NewRecorder(s, 16)
	running := make(chan struct{})
	var err error
	within(t, 10*time.Second, "Run", func() {
		go func() { <-running; close(trigger) }()
		err = Run(trigger, r, 1, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) {
			StartHolder(ctx, wg, steps("s0001",
				func(context.Context) (uint64, error) { return 3, nil },
				func(ctx context.Context, epoch uint64) (string, error, error) {
					close(running)
					<-ctx.Done()
					return ShutdownInFlightCause, nil, nil
				}), r, setup, tick)
		})
	})
	if err != nil || setup.Count() != 0 {
		t.Fatalf("a holder whose guard ran: %v, setup failures %d; want nil, 0", err, setup.Count())
	}
	var ops []string
	for _, x := range s.records(t) {
		ops = append(ops, x.Op)
		if x.Op == "fence" && (!x.Declared || x.Epoch != 3) {
			t.Fatalf("fence %+v: want declared at epoch 3", x)
		}
	}
	if strings.Join(ops, ",") != "start,assigned,stop,fence" {
		t.Fatalf("records %v: want start,assigned,stop,fence", ops)
	}
}
