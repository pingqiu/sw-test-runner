package testkit

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPollClampsProbeAndInterval(t *testing.T) {
	ctx, cancel := Deadline(t, context.Background(), 50*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	calls := 0
	start := time.Now()
	err := Poll(ctx, time.Hour, func(probe context.Context) (bool, error) {
		calls++
		got, ok := probe.Deadline()
		if !ok || !got.Equal(deadline) {
			t.Errorf("probe deadline %v, want %v", got, deadline)
		}
		return false, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 || time.Since(start) > time.Second {
		t.Fatalf("poll err=%v, calls=%d, elapsed=%v", err, calls, time.Since(start))
	}
}

func TestStuckJoinPreservesFixture(t *testing.T) {
	var path string
	tornDown := false
	t.Run("unjoined worker", func(t *testing.T) {
		f := NewFixture(t)
		path = f.Dir()
		f.Cleanup(func() { tornDown = true })
		ctx, cancel := Deadline(t, context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := f.Join(ctx, make(chan struct{})); !errors.Is(err, context.DeadlineExceeded) || !f.Stuck() {
			t.Fatalf("join err=%v, stuck=%v", err, f.Stuck())
		}
	})
	defer os.RemoveAll(path)
	if tornDown {
		t.Fatal("teardown ran beneath stuck worker")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("fixture was removed: %v", err)
	}
}

func TestJoinedFixtureIsRemoved(t *testing.T) {
	var path string
	t.Run("joined worker", func(t *testing.T) {
		f := NewFixture(t)
		path = f.Dir()
		done := make(chan struct{})
		close(done)
		if err := f.Join(context.Background(), done); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("fixture still present: %v", err)
	}
}

func TestEarlyReturnSettlesWorkerBeforeFixtureCleanup(t *testing.T) {
	var tornDown bool
	t.Run("leave before join", func(t *testing.T) {
		f := NewFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		started := make(chan struct{})
		f.OwnWorker(cancel, done, time.Second)
		f.Cleanup(func() {
			select {
			case <-done:
				tornDown = true
			default:
				t.Error("fixture teardown preceded worker completion")
			}
		})
		// Register before launching. The early return deliberately omits Join.
		go func() {
			defer close(done)
			close(started)
			select {
			case <-ctx.Done():
			}
		}()
		startCtx, stop := Deadline(t, context.Background(), time.Second)
		defer stop()
		if err := f.Join(startCtx, started); err != nil {
			t.Fatal(err)
		}
		return
	})
	if !tornDown {
		t.Fatal("settled fixture was not cleaned")
	}
}
func TestEarlyReturnCancelsAllWorkersBeforeJoining(t *testing.T) {
	var tornDown bool
	var dir string
	t.Run("consumer depends on producer", func(t *testing.T) {
		f := NewFixture(t)
		dir = f.Dir()
		producer, cancelProducer := Deadline(t, context.Background(), 2*time.Second)
		producerDone := make(chan struct{})
		consumer, cancelConsumer := Deadline(t, context.Background(), 2*time.Second)
		consumerDone := make(chan struct{})
		f.OwnWorker(cancelProducer, producerDone, 200*time.Millisecond)
		f.OwnWorker(cancelConsumer, consumerDone, 200*time.Millisecond)
		f.Cleanup(func() { tornDown = true })
		go func() {
			defer close(producerDone)
			select {
			case <-producer.Done():
			}
		}()
		go func() {
			defer close(consumerDone)
			select {
			case <-consumer.Done():
			}
			limit, cancel := Deadline(t, context.Background(), 2*time.Second)
			defer cancel()
			select {
			case <-producerDone:
			case <-limit.Done():
				t.Error("producer did not stop after cancellation")
			}
		}()
		// Leave before explicit joins, as an early assertion would.
	})
	defer os.RemoveAll(dir)
	if !tornDown {
		t.Fatal("dependent workers prevented fixture cleanup")
	}
}
