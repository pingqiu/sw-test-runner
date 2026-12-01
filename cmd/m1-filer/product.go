//go:build ignore

// The product side of the driver: the only files that import the product.
// They carry the build line above, so the runner module never compiles them;
// scenarios/m1/build-m1filer.sh compiles them with the rest of this package
// inside the run's PRODUCT_SRC checkout (an overlay: nothing is written
// there), as the v3block pack builds v3ctl.

package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// headCause is the cut's HEAD write: a commit (layout/head_cause.go).
const headCause = layout.CauseCommit

// session is the writer session the driver's chunks carry (LayoutStore.Create
// refuses none; Stat refuses an object without one).
const session = "m1-filer"

// chunkBytes is the geometry's chunk size, the product's default (4 MiB); the
// chunks themselves are tiny, the VOLUME record only declares it.
const chunkBytes = 4 << 20

func init() {
	if shardSize != layout.ShardSize {
		panic(fmt.Sprintf("m1-filer: shardSize %d, the product's layout.ShardSize %d", shardSize, layout.ShardSize))
	}
	openProduct = func(cfg config) (product, func() error, error) {
		sw, err := chunkstore.DialSWFS(chunkstore.SWFSConfig{FilerGRPC: cfg.filerGRPC})
		if err != nil {
			return nil, nil, err
		}
		p, err := newSWProduct(sw, sw, cfg.base, cfg.seed, cfg.perVol)
		if err != nil {
			sw.Close()
			return nil, nil, err
		}
		return p, sw.Close, nil
	}
}

// swProduct is the port over the product's chunkstore: a BCatalog over the
// product's Filer and Blobs, each wrapped to time its calls.
type swProduct struct {
	f      chunkstore.Filer
	cat    *chunkstore.BCatalog
	base   string
	seed   string
	perVol int64
	mu     sync.Mutex
	stores map[int]*chunkstore.LayoutStore
}

func newSWProduct(f chunkstore.Filer, b chunkstore.Blobs, base, seed string, perVol int64) (*swProduct, error) {
	tf, tb := &timedFiler{f}, wrapBlobs(b)
	cat, err := chunkstore.NewBCatalog(tf, tb, base)
	if err != nil {
		return nil, err
	}
	p := &swProduct{f: tf, cat: cat, base: base, seed: seed, perVol: perVol, stores: map[int]*chunkstore.LayoutStore{}}
	return p, nil
}

func (p *swProduct) ref(k int) chunkstore.VolumeRef {
	return chunkstore.VolumeRef{Name: volumeName(k), ID: volumeID(p.seed, k)}
}

// store returns the k-th volume's LayoutStore.
func (p *swProduct) store(k int) *chunkstore.LayoutStore {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.stores[k]; ok {
		return s
	}
	s, err := p.cat.Store(p.ref(k))
	if err != nil {
		panic(err) // a clean base and a non-zero id: cannot fail
	}
	p.stores[k] = s
	return s
}

func (p *swProduct) VolumeDir(k int) string {
	p.store(k)
	return p.ref(k).Dir()
}

func (p *swProduct) ChunkKey(k int, idx uint64) string { return chunkRel(volumeID(p.seed, k), idx) }

func (p *swProduct) Authority() string { return "stand-in, no master" }

func answerOf(pr *probe, outcome, reason string, err error) answer {
	return answer{Outcome: outcome, Reason: reason, Err: errText(err), Sub: pr.calls}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// typed is the outcome of an operation whose answer came from one product
// sub-call: that call's own error types it when it ran (it separates a
// not-found from a refusal the layout code folds together); otherwise the
// operation's error does.
func typed(pr *probe, method string, err error) (string, string) {
	if sub, ran := pr.lastErr(method); ran {
		if err == nil {
			return outOK, ""
		}
		return classify(sub)
	}
	return classify(err)
}

func (p *swProduct) CreateVolume(ctx context.Context, k int) answer {
	pr := &probe{}
	geometry := layout.Geometry{SizeBytes: uint64(p.perVol) * chunkBytes, BlockSize: 4096, ChunkBytes: chunkBytes}
	_, err := p.cat.CreateVolume(withProbe(ctx, pr), p.ref(k), geometry)
	o, r := classify(err)
	return answerOf(pr, o, r, err)
}

// CreateChunk: LayoutStore.Create: the needle (Blobs.Put), then the
// exclusive CreateEntry.
func (p *swProduct) CreateChunk(ctx context.Context, k int, idx uint64) answer {
	pr := &probe{}
	id := volumeID(p.seed, k)
	err := p.store(k).Create(withProbe(ctx, pr), chunkRel(id, idx), payload(id, idx), session)
	o, r := typed(pr, "Filer.CreateEntry", err)
	return answerOf(pr, o, r, err)
}

func (p *swProduct) StatChunk(ctx context.Context, k int, idx uint64) answer {
	pr := &probe{}
	_, found, err := p.store(k).Stat(withProbe(ctx, pr), chunkRel(volumeID(p.seed, k), idx))
	o, r := classify(err)
	if err == nil && !found {
		o, r = outUnknown, "not_found"
	}
	return answerOf(pr, o, r, err)
}

func (p *swProduct) ReadHead(ctx context.Context, k int) (headView, answer) {
	pr := &probe{}
	h, found, err := p.store(k).ReadHead(withProbe(ctx, pr))
	o, r := classify(err)
	if err == nil && !found {
		o, r = outUnknown, "not_found"
	}
	return headView{Gen: h.Gen, State: h.State, v: h}, answerOf(pr, o, r, err)
}

// UpdateHead: LayoutStore.UpdateHead(expectedGen, h, the cut's cause): an
// UpdateEntry conditional on {gen, volume} (an exclusive create at gen 0).
func (p *swProduct) UpdateHead(ctx context.Context, k int, h headView, expectedGen uint64) answer {
	pr := &probe{}
	head, _ := h.v.(layout.Head)
	err := p.store(k).UpdateHead(withProbe(ctx, pr), expectedGen, head, headCause)
	method := "Filer.UpdateEntry"
	if expectedGen == 0 {
		method = "Filer.CreateEntry"
	}
	o, r := typed(pr, method, err)
	return answerOf(pr, o, r, err)
}

// ListShards lists the pool's directory as the product's catalog does
// (BCatalog.listObjects lists pool/ for its shard directories).
func (p *swProduct) ListShards(ctx context.Context, k int, after string, limit int) ([]string, answer) {
	pr := &probe{}
	es, err := p.f.ListEntries(withProbe(ctx, pr), path.Join(p.base, p.ref(k).Dir(), layout.PoolDir), "", after, uint32(limit))
	var names []string
	for _, e := range es {
		if !e.IsDirectory {
			err = fmt.Errorf("%w: pool entry %q is not a directory", layout.ErrCorrupt, e.Name)
			break
		}
		names = append(names, e.Name)
	}
	o, r := classify(err)
	return names, answerOf(pr, o, r, err)
}

func (p *swProduct) ListShard(ctx context.Context, k int, shard uint64, after string, limit int) ([]listed, answer) {
	pr := &probe{}
	names, err := p.store(k).ListChunkCandidates(withProbe(ctx, pr), shard, after, uint32(limit))
	id := volumeID(p.seed, k)
	out := make([]listed, 0, len(names))
	for _, n := range names {
		out = append(out, listed{Index: n.Index, Name: n.String(), Ours: n == layout.NameChunk(n.Index, payload(id, n.Index))})
	}
	o, r := classify(err)
	return out, answerOf(pr, o, r, err)
}

// noMaster is the delete authority without a blockmaster (the ruling: no
// master in M1). The product's delete asks its authority to reserve the
// volume and to confirm no live lease; with no master there is no lease and
// nothing to reserve, so both answer yes. Everything else (HEAD deleting,
// the listing, each conditional object delete, HEAD deleted) is the
// product's layout.DeleteVolume. Each delete records it as a stand-in.
type noMaster struct{}

func (noMaster) Reserve(context.Context) error     { return nil }
func (noMaster) NoLiveLease(context.Context) error { return nil }

// DeleteVolume: one sweep of BCatalog.DeleteVolume (layout.DeleteVolume),
// the call the product's ops chunk volume-delete makes.
func (p *swProduct) DeleteVolume(ctx context.Context, k int, progress func(int, bool), sub func(string, int64, string)) (answer, bool) {
	pr := &probe{sink: sub}
	_, err := p.cat.DeleteVolume(withProbe(ctx, pr), p.ref(k), noMaster{}, func(d layout.DeleteProgress) {
		if d.Object == "" {
			progress(len(d.Objects), false)
		} else if d.Done {
			progress(0, true)
		}
	})
	o, r := classify(err)
	return answerOf(pr, o, r, err), transient(err)
}

// transient is the product CLI's retry rule for a delete sweep
// (cmd/sw-block/chunk_volume_delete.go): a deadline or an unavailable filer.
func transient(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded || status.Code(err) == codes.Unavailable
}
