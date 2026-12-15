package actions

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// testSeams is the one teardown of every within control: release every
// probe the test holds, join them (bounded), then restore every seam and
// close every fixture, in that order, latest first. A probe not joined in
// the bound stops the test process (a panic) before any sibling case or
// fixture cleanup goes on with it still running. teardown runs once: at
// the test's end (t.Cleanup) or earlier when the test calls it.
type testSeams struct {
	t        *testing.T
	once     sync.Once
	releases []func()
	joins    []*sync.WaitGroup
	restores []func()
}

const seamJoinBound = 3 * time.Second

var seamsByTest sync.Map // *testing.T -> *testSeams

// newSeams starts t's teardown; seamsOf finds it again (one per test).
func newSeams(t *testing.T) *testSeams {
	s := &testSeams{t: t}
	seamsByTest.Store(t, s)
	t.Cleanup(func() {
		s.teardown()
		seamsByTest.Delete(t)
	})
	return s
}

func seamsOf(t *testing.T) *testSeams {
	if s, ok := seamsByTest.Load(t); ok {
		return s.(*testSeams)
	}
	return newSeams(t)
}

// release adds a probe release (closing a test's release channel); join a
// probe group to join; restore a seam's restore or a fixture's close.
func (s *testSeams) release(f func())        { s.releases = append(s.releases, f) }
func (s *testSeams) join(wg *sync.WaitGroup) { s.joins = append(s.joins, wg) }
func (s *testSeams) restore(f func())        { s.restores = append(s.restores, f) }

func (s *testSeams) teardown() {
	s.once.Do(func() {
		for _, r := range s.releases {
			r()
		}
		deadline := time.Now().Add(seamJoinBound)
		for i, wg := range s.joins {
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(time.Until(deadline)):
				// Fail stop: no sibling case or fixture cleanup may go on
				// beside a probe still running.
				panic(fmt.Sprintf("%s: probe group %d still running %s after its release: not joined", s.t.Name(), i, seamJoinBound))
			}
		}
		for i := len(s.restores) - 1; i >= 0; i-- {
			s.restores[i]()
		}
	})
}
