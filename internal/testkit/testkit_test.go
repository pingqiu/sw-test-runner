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
	t.Run("unjoined worker", func(t *testing.T) {
		f := NewFixture(t)
		path = f.Dir()
		ctx, cancel := Deadline(t, context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := f.Join(ctx, make(chan struct{})); !errors.Is(err, context.DeadlineExceeded) || !f.Stuck() {
			t.Fatalf("join err=%v, stuck=%v", err, f.Stuck())
		}
	})
	defer os.RemoveAll(path)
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
