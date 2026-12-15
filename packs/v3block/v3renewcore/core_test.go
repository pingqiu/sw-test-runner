package v3renewcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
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

// settleBound bounds every settlement join.
const settleBound = 10 * time.Second

// settle is registered BEFORE a worker is launched: at cleanup (after a
// pass, a failed assertion or a timeout) it runs stop (releasing whatever
// the worker may wait on), then joins done within settleBound. A worker that
// does not end is a stranded goroutine over a fixture about to be torn down:
// the test binary stops there (panic), never continuing as if it settled.
func settle(t *testing.T, what string, stop func(), done <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(settleBound):
			panic(fmt.Sprintf("%s did not settle within %s after its stop: stopping before teardown", what, settleBound))
		}
	})
}

// await waits for done within d; a timeout fails the test (the worker is
// settled by its own registered settle, not by this wait).
func await(t *testing.T, done <-chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not happen within %s", what, d)
	}
}

func onceCloser(ch chan struct{}) func() {
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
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
// each time, and Close answers the overload once the sink is released. The
// gate's release and the recorder's close are settled at cleanup whatever
// happens before.
func TestPutNeverBlocksOnAStalledSink(t *testing.T) {
	const capacity = 4
	s := &sink{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	release := onceCloser(s.gate)
	r := NewRecorder(s, capacity)
	closed := make(chan struct{})
	var closeErr error
	var closeOnce sync.Once
	closeRecorder := func() { closeOnce.Do(func() { go func() { closeErr = r.Close(); close(closed) }() }) }
	settle(t, "the recorder", func() { release(); closeRecorder() }, closed)

	r.Put(Record{Op: "renew", Volume: "first"})
	await(t, s.entered, 5*time.Second, "the writer's entry into the held Write")
	puts := make(chan struct{})
	go func() {
		defer close(puts)
		for i := 0; i < capacity+1; i++ {
			r.Put(Record{Op: "renew", Volume: "s0001"})
		}
	}()
	settle(t, "the putter", release, puts)
	await(t, puts, 5*time.Second, "capacity+1 Puts on a full queue")
	release()
	closeRecorder()
	await(t, closed, settleBound, "the recorder's close")
	if !errors.Is(closeErr, ErrRecordOverload) {
		t.Fatalf("Close after capacity+1 records behind a held write: %v; want ErrRecordOverload", closeErr)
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

// parkedInJoin reports whether Run's goroutine is parked on the channel
// receive in joinProducers itself: a goroutine in state "chan receive" whose
// first frame below the runtime's park is joinProducers (so not a receive
// inside a witness callback it called), itself called from Run. It reads the
// scheduler's own record (the goroutine dump), not time.
func parkedInJoin() bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		lines := strings.Split(g, "\n")
		if len(lines) == 0 || !strings.Contains(lines[0], "[chan receive") {
			continue
		}
		var funcs []string // the function lines, innermost first (each frame: a function line, then its file line)
		for i := 1; i < len(lines); i += 2 {
			funcs = append(funcs, strings.TrimSpace(lines[i]))
		}
		k := 0
		for k < len(funcs) && strings.HasPrefix(funcs[k], "runtime.") {
			k++
		}
		if k+1 < len(funcs) && strings.Contains(funcs[k], "v3renewcore.joinProducers(") && strings.Contains(funcs[k+1], "v3renewcore.Run(") {
			return true
		}
	}
	return false
}

// errJoinDidNotWait marks a control failure caused by the join returning, or
// the records closing, while every producer was still held (not by a
// timeout, which fails the test instead).
var errJoinDidNotWait = errors.New("the join did not wait for the held producers")

// joinControl runs the lifecycle with `holders` producers held after the
// cancel, Run's join set to joinFn (the real one, or a mutant), and answers
// whether the join waited for the producers:
//   - with every producer held, Run must be observed parked in
//     joinProducers' receive before joinedWitness or beforeCloseWitness
//     fires (either firing first: the join did not wait);
//   - released, the producers end, and joinedWitness must then see every
//     one of them ended; the records are start, stop, then every fence.
//
// The producers are tracked by the fixture's own WaitGroup and joined
// (bounded) independently of Run's return; Run is joined too. The hooks are
// restored only once both joins succeeded: a failed join panics without
// touching them, so nothing races a known-unjoined Run.
func joinControl(t *testing.T, holders int, joinFn func(<-chan struct{})) error {
	t.Helper()
	s := &sink{}
	r := NewRecorder(s, 64)
	trigger, release := make(chan struct{}), make(chan struct{})
	fireTrigger, letGo := onceCloser(trigger), onceCloser(release)
	held := make(chan struct{}, holders)
	var ended atomic.Int64
	joined := make(chan int64, 1)
	closing := make(chan struct{}, 1)
	join = joinFn
	joinedWitness = func() { joined <- ended.Load() }
	beforeCloseWitness = func() { closing <- struct{}{} }
	var producers sync.WaitGroup
	producersDone, runDone := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		fireTrigger()
		letGo()
		for _, w := range []struct {
			what string
			done <-chan struct{}
		}{{"the fixture's producers", producersDone}, {"Run", runDone}} {
			select {
			case <-w.done:
			case <-time.After(settleBound):
				panic(fmt.Sprintf("%s did not settle within %s after the release: stopping, hooks left as set", w.what, settleBound))
			}
		}
		join, joinWitness, joinedWitness, beforeCloseWitness = joinProducers, nil, nil, nil
	})
	var result error
	spawned := make(chan struct{})
	go func() {
		defer close(runDone)
		result = Run(trigger, r, holders, tick, &Setup{}, func(ctx context.Context, wg *sync.WaitGroup) {
			for i := 0; i < holders; i++ {
				wg.Add(2) // a holder and its heartbeat
				producers.Add(2)
				go func() {
					defer producers.Done()
					defer wg.Done()
					<-ctx.Done()
					held <- struct{}{} // at the hold, after the cancel
					<-release
					r.Put(Record{Op: "fence", Volume: "s000x", Cause: ShutdownCause, Declared: Declared(ShutdownCause)})
					ended.Add(1)
				}()
				go func() { defer producers.Done(); defer wg.Done(); <-ctx.Done() }()
			}
			close(spawned)
		})
	}()
	await(t, spawned, settleBound, "the producers' spawn")
	go func() { producers.Wait(); close(producersDone) }()
	fireTrigger()
	for i := 0; i < holders; i++ {
		await(t, held, settleBound, fmt.Sprintf("producer %d at its hold after the cancel", i+1))
	}
	deadline := time.Now().Add(settleBound)
	for !parkedInJoin() {
		select {
		case n := <-joined:
			return fmt.Errorf("%w: it returned with %d of %d producers ended, every one still held", errJoinDidNotWait, n, holders)
		case <-closing:
			return fmt.Errorf("%w: Run reached its records' close with every producer still held", errJoinDidNotWait)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("Run was never observed parked in its join, and neither returned from it nor closed")
		}
		runtime.Gosched()
	}
	letGo()
	await(t, runDone, settleBound, "Run after the release")
	select {
	case n := <-joined:
		if n != int64(holders) {
			return fmt.Errorf("the join returned with %d of %d producers ended", n, holders)
		}
	default:
		return errors.New("the join never returned")
	}
	if result != nil {
		return result
	}
	recs := s.records(t)
	if len(recs) != 2+holders || recs[0].Op != "start" || recs[1].Op != "stop" {
		return fmt.Errorf("records %+v: want start, stop, then %d fences", recs, holders)
	}
	for _, f := range recs[2:] {
		if f.Op != "fence" || !f.Declared {
			return fmt.Errorf("after the stop: %+v; want declared fences only", f)
		}
	}
	if !s.closed {
		return errors.New("the records were not closed")
	}
	return nil
}

// The stop record precedes every shutdown fence, and Run's join waits for
// every producer before its records close.
func TestStopPrecedesShutdownFencesAndEveryProducerIsJoined(t *testing.T) {
	if err := joinControl(t, 3, joinProducers); err != nil {
		t.Fatal(err)
	}
}

// The control is not vacuous. A wait-only mutant (the receive deleted, both
// witnesses kept) and an empty join each fail it.
func TestTheJoinControlCatchesAJoinThatDoesNotWait(t *testing.T) {
	mutants := map[string]func(<-chan struct{}){
		"wait deleted, witnesses kept": func(<-chan struct{}) {
			if joinWitness != nil {
				joinWitness()
			}
			if joinedWitness != nil {
				joinedWitness()
			}
		},
		"empty join": func(<-chan struct{}) {},
	}
	for name, m := range mutants {
		t.Run(name, func(t *testing.T) {
			if err := joinControl(t, 3, m); !errors.Is(err, errJoinDidNotWait) {
				t.Fatalf("the join control with the %s: %v; want it rejected for returning or closing with the producers held", name, err)
			}
		})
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

// runOne runs the lifecycle with one scripted holder; the trigger fires when
// ready closes. Run and the trigger's waiter are settled at cleanup.
func runOne(t *testing.T, s *sink, setup *Setup, ready chan struct{}, h func(r *Recorder) HolderSteps) error {
	t.Helper()
	trigger := make(chan struct{})
	fireTrigger := onceCloser(trigger)
	abort := make(chan struct{})
	stopWaiter := onceCloser(abort)
	waiterDone, done := make(chan struct{}), make(chan struct{})
	settle(t, "the trigger's waiter", stopWaiter, waiterDone)
	settle(t, "Run", fireTrigger, done)
	go func() {
		defer close(waiterDone)
		select {
		case <-ready:
			fireTrigger()
		case <-abort:
		}
	}()
	r := NewRecorder(s, 16)
	var err error
	go func() {
		defer close(done)
		err = Run(trigger, r, 1, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) { StartHolder(ctx, wg, h(r), r, setup, tick) })
	}()
	await(t, done, settleBound, "Run")
	return err
}

// The integration path through StartHolder and Run: the stop arrives while
// the holder still waits for its first assignment. No guard ran and the
// requested load never started for it: a setup failure, exit 1, never 0.
func TestStopDuringTheAssignmentWaitIsASetupFailure(t *testing.T) {
	s, setup, waiting := &sink{}, &Setup{}, make(chan struct{})
	signal := onceCloser(waiting)
	err := runOne(t, s, setup, waiting, func(*Recorder) HolderSteps {
		return steps("s0001",
			func(ctx context.Context) (uint64, error) { signal(); <-ctx.Done(); return 0, ctx.Err() },
			func(context.Context, uint64) (string, error, error) { t.Error("a guard ran"); return "", nil, nil })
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
	s, setup, running := &sink{}, &Setup{}, make(chan struct{})
	signal := onceCloser(running)
	err := runOne(t, s, setup, running, func(*Recorder) HolderSteps {
		return steps("s0001",
			func(context.Context) (uint64, error) { return 3, nil },
			func(ctx context.Context, epoch uint64) (string, error, error) {
				signal()
				<-ctx.Done()
				return ShutdownInFlightCause, nil, nil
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
