package randomrun

import (
	"math/rand/v2"
	"testing"
	"time"
)

// paceModel is a model with one ordinary operation "w" on "a", offered only
// while ready; with paces set it is a Pacer that asks for that wait. Every
// other Model method is the embedded nil interface's: a call panics.
type paceModel struct {
	Model
	ready bool
	pace  time.Duration
}

type pacingModel struct{ *paceModel }

func (p pacingModel) Pace() (time.Duration, bool) { return p.pace, p.pace > 0 }

func (m *paceModel) Operations() Operations {
	w := 1
	return Operations{Operations: []Operation{{Action: "w", Weight: &w, Cost: 1}}}
}
func (m *paceModel) Begin([]string, bool) error { return nil }
func (m *paceModel) Due() []Op                  { return nil }
func (m *paceModel) Negatives() []Op            { return nil }
func (m *paceModel) State(string) string        { return "s" }
func (m *paceModel) Before(Op) []Op             { return nil }
func (m *paceModel) Ordinary(*rand.Rand, int) []Op {
	if !m.ready {
		return nil
	}
	return []Op{{Action: "w", Volume: "a", Params: map[string]string{}}}
}

func paceGen(t *testing.T, m Model) *Generator {
	t.Helper()
	g, err := New(Config{Seed: 1, Ops: 10, Pool: []string{"a"}}, m)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A Pacer with nothing to offer asks for a wait: Next proposes nothing, the
// run is not ended, and Pause gives the wait once; the next Next proposes
// what the model offers by then.
func TestAPacerWithNothingNowWaitsInsteadOfEnding(t *testing.T) {
	m := &paceModel{pace: 5 * time.Second}
	g := paceGen(t, pacingModel{m})
	if o, ok := g.Next(); ok {
		t.Fatalf("proposed %+v with nothing to offer", o)
	}
	if g.Ended() != "" {
		t.Fatalf("ended %q: a pacing model's run waits", g.Ended())
	}
	if d := g.Pause(); d != 5*time.Second {
		t.Fatalf("pause %v, want 5s", d)
	}
	if d := g.Pause(); d != 0 {
		t.Fatalf("pause given twice: %v", d)
	}
	m.ready = true
	if o, ok := g.Next(); !ok || o.Action != "w" {
		t.Fatalf("after the wait: %+v %v, ended %q", o, ok, g.Ended())
	}
}

// Without a Pacer, or when the Pacer has no wait (a model without a run
// clock), nothing to offer ends the run as before: pool exhausted, no pause.
func TestNothingToOfferEndsTheRunWithoutAPacer(t *testing.T) {
	for name, m := range map[string]Model{
		"no pacer":    &paceModel{},
		"no wait now": pacingModel{&paceModel{}},
	} {
		g := paceGen(t, m)
		if _, ok := g.Next(); ok {
			t.Fatalf("%s: proposed with nothing to offer", name)
		}
		if g.Ended() != "pool exhausted" || g.Pause() != 0 {
			t.Fatalf("%s: ended %q, pause %v; want pool exhausted, no pause", name, g.Ended(), g.Pause())
		}
	}
}
