package v3renewcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// sink is an in-memory records file: writes can be held (gate) or fail.
type sink struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	gate     chan struct{} // when set, each Write waits for it to close
	writeErr error
	closeErr error
	closed   bool
}

func (s *sink) Write(p []byte) (int, error) {
	if s.gate != nil {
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

var clock int64

func tick() int64 { clock++; return clock }

// A real fence that latched first keeps its own cause when the stop arrives
// second: attribution reads the guard's latched cause, never the context.
func TestDeclaredReadsTheLatchedCauseNotTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	expiry := "lease expired at 2026-12-07T15:00:00Z without a successful renewal" // latched first
	cancel()                                                                       // the stop arrives second
	if ctx.Err() == nil {
		t.Fatal("setup: the context should be cancelled")
	}
	if Declared(expiry) {
		t.Fatal("a real expiry fence latched before the stop was relabelled as the renewer's own shutdown")
	}
	if !Declared(ShutdownCause) {
		t.Fatal("the guard's own shutdown cause must be declared")
	}
	if Declared("") {
		t.Fatal("no cause at all is not the renewer's stop")
	}
}

// Put never waits for the sink: with the writer held on a stalled write and
// the queue full, Put returns at once and drops; Close then answers the
// overload (the measurement is not whole), never a silent success.
func TestPutNeverBlocksOnAStalledSink(t *testing.T) {
	s := &sink{gate: make(chan struct{})}
	r := NewRecorder(s, 2)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			r.Put(Record{Op: "renew", Volume: "s0001", Code: "ok"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Put blocked on a stalled sink: recording sits on the guard's timing path")
	}
	close(s.gate)
	if err := r.Close(); !errors.Is(err, ErrRecordOverload) {
		t.Fatalf("Close after drops: %v; want ErrRecordOverload", err)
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

// The stop record is queued before the producers' context is cancelled, so
// every fence the stop causes follows it; every producer (holders and their
// heartbeats) is joined before the records are closed, so a producer still
// finishing is never cut off.
func TestStopPrecedesShutdownFencesAndEveryProducerIsJoined(t *testing.T) {
	s := &sink{}
	r := NewRecorder(s, 64)
	trigger, release := make(chan struct{}), make(chan struct{})
	setup := &Setup{}
	returned := make(chan error, 1)
	go func() {
		returned <- Run(trigger, r, 3, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) {
			for i := 0; i < 3; i++ {
				wg.Add(2) // a holder and its heartbeat
				go func() {
					defer wg.Done()
					<-ctx.Done()
					<-release // held after the cancel
					r.Put(Record{Op: "fence", Volume: "s000x", Cause: ShutdownCause, Declared: Declared(ShutdownCause)})
				}()
				go func() { defer wg.Done(); <-ctx.Done() }()
			}
		})
	}()
	close(trigger)
	select {
	case err := <-returned:
		t.Fatalf("Run returned (%v) while a producer was still held: producers not joined before the close", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-returned; err != nil {
		t.Fatal(err)
	}
	recs := s.records(t)
	if len(recs) != 5 || recs[0].Op != "start" || recs[1].Op != "stop" {
		t.Fatalf("records %+v: want start, stop, then the 3 fences", recs)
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

// Every holder ending before the stop is noted in the stop record. Holders
// whose guards fenced end: a product outcome the judge reads from the
// records (R1), not a renewer failure. Holders that never reached their
// guard (setup failures) end too, early, and those fail the run.
func TestEveryProducerEndingBeforeTheStopIsNotedAndSetupFailuresFail(t *testing.T) {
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
	setup := &Setup{}
	err = Run(make(chan struct{}), NewRecorder(&sink{}, 16), 2, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) {
		wg.Add(1)
		go func() { defer wg.Done(); setup.Failed() }() // every holder fails its setup, at once
	})
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("every holder failed its setup early: %v (exit %d); want an error, exit 1", err, ExitCode(err))
	}
}

func TestASetupFailureExitsNonzero(t *testing.T) {
	trigger := make(chan struct{})
	close(trigger)
	setup := &Setup{}
	err := Run(trigger, NewRecorder(&sink{}, 16), 2, tick, setup, func(ctx context.Context, wg *sync.WaitGroup) {
		setup.Failed() // one holder never reached its guard
		wg.Add(1)
		go func() { defer wg.Done(); <-ctx.Done() }()
	})
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("a setup failure: %v (exit %d); want an error, exit 1", err, ExitCode(err))
	}
}
