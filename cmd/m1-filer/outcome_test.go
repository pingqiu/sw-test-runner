//go:build ignore

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/filerpb"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// Red: the typed outcomes come from the product's own errors. The conflict
// is refused (ENTRY_ALREADY_EXISTS as the product reports it from a create,
// ErrPrecondition from a conditional update); anything else, a lost answer
// included, is unknown. The errors are the product's, as its SWFS client and
// LayoutStore wrap them, never a string the driver matched.
func TestOutcomesAreTypedFromTheProductErrors(t *testing.T) {
	cases := []struct {
		name            string
		err             error
		outcome, reason string
	}{
		{"nil", nil, outOK, ""},
		{"exists, as SWFS.CreateEntry wraps it", fmt.Errorf("%w: /m1/v/pool/0/x", chunkstore.ErrExists), outRefused, "exists"},
		{"exists, as LayoutStore.Create returns it", layout.ErrExists, outRefused, "exists"},
		{"precondition, as SWFS.UpdateEntry wraps it", fmt.Errorf("%w: update /m1/v/HEAD: rpc error", chunkstore.ErrPrecondition), outRefused, "precondition"},
		{"precondition, as LayoutStore.UpdateHead returns it", fmt.Errorf("%w: %v", layout.ErrPrecondition, chunkstore.ErrPrecondition), outRefused, "precondition"},
		{"not found is not a refusal", fmt.Errorf("%w: update /m1/v/HEAD", chunkstore.ErrNotFound), outUnknown, "not_found"},
		{"a deadline", context.DeadlineExceeded, outUnknown, "other"},
		{"any other error", errors.New("chunkstore: create /m1/v/pool/0/x: rpc error: code = Unavailable"), outUnknown, "other"},
	}
	for _, c := range cases {
		o, r := classify(c.err)
		if o != c.outcome || r != c.reason {
			t.Errorf("%s: classify(%v) = %s/%s, want %s/%s", c.name, c.err, o, r, c.outcome, c.reason)
		}
	}
}

// conflictFiler answers every create with the product's exclusive-create
// refusal and every update with its precondition refusal, as SWFS maps the
// filer's ENTRY_ALREADY_EXISTS and FailedPrecondition; flaky answers every
// call with a transport error.
type conflictFiler struct {
	chunkstore.Filer
	flaky bool
}

func (f *conflictFiler) CreateEntry(ctx context.Context, dir string, e *filerpb.Entry, oExcl bool) error {
	if f.flaky {
		return errors.New("chunkstore: create: rpc error: code = Unavailable")
	}
	if e.Name == layout.HeadName || e.Name == layout.VolumeName {
		return f.Filer.CreateEntry(ctx, dir, e, oExcl)
	}
	return fmt.Errorf("%w: %s/%s", chunkstore.ErrExists, dir, e.Name)
}

func (f *conflictFiler) UpdateEntry(ctx context.Context, dir string, e *filerpb.Entry, expected map[string][]byte) error {
	if f.flaky {
		return errors.New("chunkstore: update: rpc error: code = Unavailable")
	}
	return fmt.Errorf("%w: update %s/%s: rpc error: code = FailedPrecondition", chunkstore.ErrPrecondition, dir, e.Name)
}

// Red: through the driver's own operations over a fake filer, a create
// conflict and an update conflict are recorded refused, a transport error
// unknown, each with the product sub-call that answered.
func TestDriverOperationsRecordTypedOutcomes(t *testing.T) {
	for _, flaky := range []bool{false, true} {
		mem := chunkstore.NewMemFiler()
		d, p, out := productDriver(t, &conflictFiler{Filer: mem}, 4)
		ctx := context.Background()
		if err := d.ensureVolumes(ctx, 1); err != nil {
			t.Fatal(err)
		}
		p.f.(*timedFiler).inner.(*conflictFiler).flaky = flaky
		k := opKey{Op: opCreate, Phase: "fill", Point: "t", N: 1, C: 1}
		d.createOne(ctx, k, 0, true)
		v := d.vols[0]
		h, _, err := p.store(0).ReadHead(ctx)
		if flaky {
			h = layout.Unclaimed(volumeID("seed-1", 0), nil)
			h.Gen = 1
		} else if err != nil {
			t.Fatal(err)
		}
		d.updateOne(ctx, opKey{Op: opUpdateHead, Phase: "measure", Point: "t", N: 1, C: 1}, v, headView{Gen: h.Gen, State: h.State, v: h}, false)
		if err := d.h.flush(); err != nil {
			t.Fatal(err)
		}
		cpl := completes(t, out.Bytes())
		want := outRefused
		if flaky {
			want = outUnknown
		}
		if len(cpl) != 2 {
			t.Fatalf("flaky=%v: %d completions, want 2: %s", flaky, len(cpl), out.String())
		}
		for _, c := range cpl {
			if c.Outcome != want {
				t.Errorf("flaky=%v: %s outcome %s (%s), want %s", flaky, c.Op, c.Outcome, c.Err, want)
			}
			sub := ""
			for _, s := range c.Sub {
				if s.O == want {
					sub = s.M
				}
			}
			if wantSub := map[string]string{opCreate: "Filer.CreateEntry", opUpdateHead: "Filer.UpdateEntry"}[c.Op]; sub != wantSub {
				t.Errorf("flaky=%v: %s answered by sub-call %q, want %s: %+v", flaky, c.Op, sub, wantSub, c.Sub)
			}
		}
	}
}
