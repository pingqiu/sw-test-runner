package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// Operation names: the product functions each measured operation calls.
const (
	opCreateVolume = "BCatalog.CreateVolume"
	opCreate       = "LayoutStore.Create"
	opStat         = "LayoutStore.Stat"
	opReadHead     = "LayoutStore.ReadHead"
	opUpdateHead   = "LayoutStore.UpdateHead"
	opList         = "LayoutStore.ListChunkCandidates"
	opDeleteVolume = "BCatalog.DeleteVolume"
)

// headCause is the cut's HEAD write: a commit (layout/head_cause.go).
const headCause = layout.CauseCommit

// session is the writer session the driver's chunks carry (LayoutStore.Create
// refuses none; Stat refuses an object without one).
const session = "m1-filer"

// pageSize is the product's list page (cleaning, verify and the catalog all
// page at 1000).
const pageSize = 1000

// chunkBytes is the geometry's chunk size, the product's default (4 MiB); the
// chunks themselves are tiny, the VOLUME record only declares it.
const chunkBytes = 4 << 20

type vol struct {
	k     int
	ref   chunkstore.VolumeRef
	root  string
	store *chunkstore.LayoutStore
	keys  int64 // chunks the measure draws from (its share of N)
}

type driver struct {
	h      *history
	f      chunkstore.Filer // timed, around the product's client
	b      chunkstore.Blobs // timed, around the product's client
	cat    *chunkstore.BCatalog
	base   string
	seed   string
	perVol int64
	vols   []*vol
	now    func() time.Time
	col    *collector // active while a block of operations is summarized
}

func newDriver(h *history, f chunkstore.Filer, b chunkstore.Blobs, base, seed string, perVol int64) (*driver, error) {
	if perVol <= 0 || perVol > layout.ShardSize*1<<20 {
		return nil, fmt.Errorf("per-volume chunk count %d out of range", perVol)
	}
	tf, tb := &timedFiler{f}, wrapBlobs(b)
	cat, err := chunkstore.NewBCatalog(tf, tb, base)
	if err != nil {
		return nil, err
	}
	return &driver{h: h, f: tf, b: tb, cat: cat, base: base, seed: seed, perVol: perVol, now: time.Now}, nil
}

func (d *driver) volumeRef(k int) chunkstore.VolumeRef {
	return chunkstore.VolumeRef{Name: volumeName(k), ID: volumeID(d.seed, k)}
}

func (d *driver) geometry() layout.Geometry {
	return layout.Geometry{SizeBytes: uint64(d.perVol) * chunkBytes, BlockSize: 4096, ChunkBytes: chunkBytes}
}

// volumesFor is the number of volumes n chunks fill.
func (d *driver) volumesFor(n int64) int { return int((n + d.perVol - 1) / d.perVol) }

// ensureVolumes creates (or finds, the product's create being re-runnable)
// volumes 0..v-1, through BCatalog.CreateVolume (layout.CreateVolume); no
// master, as ruled.
func (d *driver) ensureVolumes(ctx context.Context, v int) error {
	for k := len(d.vols); k < v; k++ {
		ref := d.volumeRef(k)
		st, err := d.cat.Store(ref)
		if err != nil {
			return err
		}
		key := opKey{Op: opCreateVolume, Phase: "volumes", Point: ref.Dir(), C: 1}
		id := d.h.nextID()
		t0 := d.now()
		d.h.put(invRec{K: "inv", Inv: d.h.inv, ID: id, opKey: key, Volume: ref.Dir(), T: t0.UnixNano()})
		p := &probe{}
		_, err = d.cat.CreateVolume(withProbe(ctx, p), ref, d.geometry())
		o, r := classify(err)
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: key, Volume: ref.Dir(), Outcome: o, Reason: r, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: p.calls, Err: errText(err)})
		if err != nil {
			return fmt.Errorf("create volume %s: %w", ref.Dir(), err)
		}
		d.vols = append(d.vols, &vol{k: k, ref: ref, root: path.Join(d.base, ref.Dir()), store: st})
	}
	return nil
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// begin writes an operation's invocation and returns its id and start.
func (d *driver) begin(k opKey, volume, key string) (int64, time.Time) {
	id := d.h.nextID()
	t0 := d.now()
	d.h.put(invRec{K: "inv", Inv: d.h.inv, ID: id, opKey: k, Volume: volume, Key: key, T: t0.UnixNano()})
	return id, t0
}

// typed is the outcome of an operation whose answer came from one product
// sub-call: that call's own error types it when it ran (it separates a
// not-found from a refusal the layout code folds together); otherwise the
// operation's error does.
func typed(p *probe, method string, err error) (string, string) {
	if sub, ran := p.lastErr(method); ran {
		if err == nil {
			return outOK, ""
		}
		return classify(sub)
	}
	return classify(err)
}

type createResult struct {
	outcome string
	dur     int64
	sub     []subRec
}

// createOne creates global chunk g through LayoutStore.Create: the needle
// (Blobs.Put), then the exclusive CreateEntry. Sampled operations are
// written to the history as inv and cpl; every one is returned for the
// step's histograms.
func (d *driver) createOne(ctx context.Context, k opKey, g int64, sampled bool) createResult {
	v := d.vols[g/d.perVol]
	idx := uint64(g % d.perVol)
	rel := chunkRel(v.ref.ID, idx)
	var id int64
	var t0 time.Time
	if sampled {
		id, t0 = d.begin(k, v.ref.Dir(), rel)
	} else {
		t0 = d.now()
	}
	p := &probe{}
	err := v.store.Create(withProbe(ctx, p), rel, payload(v.ref.ID, idx), session)
	dur := d.now().Sub(t0).Nanoseconds()
	o, r := typed(p, "Filer.CreateEntry", err)
	if sampled {
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: dur, T: d.now().UnixNano(), Sub: p.calls, Err: errText(err)})
	}
	return createResult{outcome: o, dur: dur, sub: p.calls}
}

// readHeadOne reads a volume's HEAD through LayoutStore.ReadHead.
func (d *driver) readHeadOne(ctx context.Context, k opKey, v *vol) (layout.Head, string) {
	id, t0 := d.begin(k, v.ref.Dir(), layout.HeadName)
	p := &probe{}
	h, found, err := v.store.ReadHead(withProbe(ctx, p))
	o, r := classify(err)
	if err == nil && !found {
		o, r = outUnknown, "not_found"
	}
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: p.calls, Gen: h.Gen, Err: errText(err)})
	return h, o
}

// updateOne writes HEAD through LayoutStore.UpdateHead with the cut's cause:
// conditional on gen h.Gen (and the volume id), writing gen+1. A stale
// update sends gen-1 and must be refused: if it is not, the completion is
// marked a violation (a result, recorded, never retried).
func (d *driver) updateOne(ctx context.Context, k opKey, v *vol, h layout.Head, stale bool) string {
	expected := h.Gen
	if stale {
		k.Variant = "stale"
		expected = h.Gen - 1
	}
	id, t0 := d.begin(k, v.ref.Dir(), layout.HeadName)
	p := &probe{}
	err := v.store.UpdateHead(withProbe(ctx, p), expected, h, headCause)
	dur := d.now().Sub(t0).Nanoseconds()
	method := "Filer.UpdateEntry"
	if expected == 0 {
		method = "Filer.CreateEntry"
	}
	o, r := typed(p, method, err)
	rec := cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: dur, T: d.now().UnixNano(), Sub: p.calls, Gen: expected, Err: errText(err)}
	if stale {
		rec.Expect = outRefused
		rec.Violation = o == outOK
	}
	d.complete(rec)
	return o
}

// statOne looks one chunk up through LayoutStore.Stat (LookupDirectoryEntry).
func (d *driver) statOne(ctx context.Context, k opKey, v *vol, idx uint64) string {
	rel := chunkRel(v.ref.ID, idx)
	id, t0 := d.begin(k, v.ref.Dir(), rel)
	p := &probe{}
	_, found, err := v.store.Stat(withProbe(ctx, p), rel)
	o, r := classify(err)
	if err == nil && !found {
		o, r = outUnknown, "not_found"
	}
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: p.calls, Err: errText(err)})
	return o
}

// listOne lists one pool shard through LayoutStore.ListChunkCandidates: its
// first page (full false), or every page until a short one (full true).
func (d *driver) listOne(ctx context.Context, k opKey, v *vol, shard uint64, full bool) string {
	k.Variant = "page"
	if full {
		k.Variant = "full"
	}
	id, t0 := d.begin(k, v.ref.Dir(), path.Join(layout.PoolDir, strconv.FormatUint(shard, 10)))
	p := &probe{}
	after, entries, pages := "", 0, 0
	var err error
	for {
		var names []layout.ChunkName
		names, err = v.store.ListChunkCandidates(withProbe(ctx, p), shard, after, pageSize)
		if err != nil {
			break
		}
		pages++
		entries += len(names)
		if !full || len(names) < pageSize {
			break
		}
		after = names[len(names)-1].String()
	}
	o, r := classify(err)
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: p.calls, Entries: entries, Pages: pages, Err: errText(err)})
	return o
}

// present lists a volume's pool as the product does (the shard directories,
// then each shard in pages of 1000 through ListChunkCandidates) and returns
// the indexes found, as a bitmap of perVol bits.
func (d *driver) present(ctx context.Context, v *vol) ([]uint64, int64, error) {
	t0 := d.now()
	bits := make([]uint64, (d.perVol+63)/64)
	var n int64
	pages := 0
	var shards []uint64
	after := ""
	for {
		es, err := d.f.ListEntries(ctx, path.Join(v.root, layout.PoolDir), "", after, pageSize)
		if err != nil {
			return nil, 0, err
		}
		pages++
		for _, e := range es {
			s, err := strconv.ParseUint(e.Name, 10, 64)
			if err != nil || !e.IsDirectory {
				return nil, 0, fmt.Errorf("%s: pool entry %q is not a shard directory", v.ref.Dir(), e.Name)
			}
			shards = append(shards, s)
		}
		if len(es) < pageSize {
			break
		}
		after = es[len(es)-1].Name
	}
	for _, s := range shards {
		after := ""
		for {
			names, err := v.store.ListChunkCandidates(ctx, s, after, pageSize)
			if err != nil {
				return nil, 0, err
			}
			pages++
			for _, c := range names {
				if int64(c.Index) >= d.perVol {
					return nil, 0, fmt.Errorf("%s: chunk %s past the per-volume count %d (another run's seed?)", v.ref.Dir(), c, d.perVol)
				}
				if c != layout.NameChunk(c.Index, payload(v.ref.ID, c.Index)) {
					return nil, 0, fmt.Errorf("%s: chunk %s is not this run's content", v.ref.Dir(), c)
				}
				if bits[c.Index/64]&(1<<(c.Index%64)) == 0 {
					bits[c.Index/64] |= 1 << (c.Index % 64)
					n++
				}
			}
			if len(names) < pageSize {
				break
			}
			after = names[len(names)-1].String()
		}
	}
	d.h.put(countRec{K: "count", Inv: d.h.inv, Volume: v.ref.Dir(), Present: n, Shards: len(shards), Pages: pages, Dur: d.now().Sub(t0).Nanoseconds()})
	return bits, n, nil
}

// fillOpts are one fill step's parameters.
type fillOpts struct {
	point  string
	target int64 // cumulative N
	c      int
	sample int64 // the step's last `sample` creates (by index) are kept raw
	rateNs int64 // progress record interval
}

// fill creates chunks up to the cumulative target, volume after volume,
// resuming from what a listing finds present: an index already there is
// skipped, a missing one (a hole left by an interrupted run) is created.
func (d *driver) fill(ctx context.Context, o fillOpts) error {
	if o.c < 1 || o.target < 0 {
		return errors.New("fill: concurrency must be positive and the target non-negative")
	}
	if err := d.ensureVolumes(ctx, d.volumesFor(o.target)); err != nil {
		return err
	}
	start := d.now()
	have := make([][]uint64, len(d.vols))
	var present int64
	for i, v := range d.vols[:d.volumesFor(o.target)] {
		b, n, err := d.present(ctx, v)
		if err != nil {
			return fmt.Errorf("fill: count %s: %w", v.ref.Dir(), err)
		}
		have[i], present = b, present+n
	}
	key := opKey{Op: opCreate, Phase: "fill", Point: o.point, N: o.target, C: o.c}
	work := make(chan int64, 4*o.c)
	var mu sync.Mutex
	whole, meta, put := &hdr{}, &hdr{}, &hdr{}
	outs := map[string]int64{}
	var done atomic.Int64
	var wg sync.WaitGroup
	flush := d.collect()
	for w := 0; w < o.c; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for g := range work {
				r := d.createOne(ctx, key, g, g >= o.target-o.sample)
				done.Add(1)
				mu.Lock()
				whole.add(r.dur)
				outs[r.outcome]++
				for _, s := range r.sub {
					switch s.M {
					case "Filer.CreateEntry":
						meta.add(s.Ns)
					case "Blobs.Put":
						put.add(s.Ns)
					}
				}
				mu.Unlock()
			}
		}()
	}
	stop := d.rateTicker(key, o.rateNs, &done, 0)
	var attempted int64
feed:
	for g := int64(0); g < o.target; g++ {
		v, idx := g/d.perVol, g%d.perVol
		if have[v][idx/64]&(1<<(idx%64)) != 0 {
			continue
		}
		select {
		case work <- g:
			attempted++
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	stop()
	wall := d.now().Sub(start).Nanoseconds()
	d.h.put(rateRec{K: "rate", Inv: d.h.inv, opKey: key, Done: done.Load(), Total: attempted, T: d.now().UnixNano()})
	for _, f := range []struct {
		field string
		h     *hdr
	}{{"dur_ns", whole}, {"Filer.CreateEntry", meta}, {"Blobs.Put", put}} {
		var out map[string]int64
		if f.field == "dur_ns" {
			out = outs
		}
		d.h.put(histRec{K: "hist", Inv: d.h.inv, opKey: key, Field: f.field, Count: f.h.n, Buckets: f.h.buckets(), Out: out})
	}
	flush()
	d.h.put(stepRec{K: "step", Inv: d.h.inv, Point: o.point, Target: o.target, Present: present, Attempted: attempted,
		OK: outs[outOK], Refused: outs[outRefused], Unknown: outs[outUnknown], C: o.c, WallNs: wall})
	return ctx.Err()
}

// collector gathers the completions written while it is active, for the
// summaries of that block of operations.
type collector struct {
	mu    sync.Mutex
	m     map[opKey]*agg
	order []opKey
}

type agg struct {
	dur                []int64
	sub                map[string][]int64 // per operation, the sum of that sub-call's ns in it
	subOrder           []string
	ok, ref, unk, viol int64
	first, last        int64
}

func (c *collector) add(r cplRec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.m[r.opKey]
	if !ok {
		a = &agg{sub: map[string][]int64{}, first: r.T - r.Dur}
		c.m[r.opKey] = a
		c.order = append(c.order, r.opKey)
	}
	a.dur = append(a.dur, r.Dur)
	per := map[string]int64{}
	var names []string
	for _, s := range r.Sub {
		if _, seen := per[s.M]; !seen {
			names = append(names, s.M)
		}
		per[s.M] += s.Ns
	}
	for _, m := range names {
		if _, seen := a.sub[m]; !seen {
			a.subOrder = append(a.subOrder, m)
		}
		a.sub[m] = append(a.sub[m], per[m])
	}
	switch r.Outcome {
	case outOK:
		a.ok++
	case outRefused:
		a.ref++
	default:
		a.unk++
	}
	if r.Violation {
		a.viol++
	}
	a.first, a.last = min(a.first, r.T-r.Dur), max(a.last, r.T)
}

// complete writes an operation's completion (and gives it to the active
// collector).
func (d *driver) complete(r cplRec) {
	d.h.put(r)
	if c := d.col; c != nil {
		c.add(r)
	}
}

// collect starts a collector; the returned func writes its summaries, one
// per (op, variant, c) for the whole duration and one per product sub-call,
// computed from the raw completions alone, and stops it.
func (d *driver) collect() func() {
	c := &collector{m: map[opKey]*agg{}}
	d.col = c
	return func() {
		d.col = nil
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, k := range c.order {
			a := c.m[k]
			d.summary(k, "dur_ns", a.dur, a, a.last-a.first)
			for _, m := range a.subOrder {
				d.summary(k, m, a.sub[m], a, a.last-a.first)
			}
		}
	}
}

// summary writes the summary of raw samples, from those samples alone.
func (d *driver) summary(k opKey, field string, raw []int64, a *agg, wall int64) {
	p50, p99, p999 := percentiles(raw)
	d.h.put(sumRec{K: "sum", Inv: d.h.inv, opKey: k, Field: field, Count: int64(len(raw)), OK: a.ok, Refused: a.ref, Unknown: a.unk,
		Violations: a.viol, P50: p50, P99: p99, P999: p999, WallNs: wall, Source: "cpl"})
}

// rateTicker writes a rate record every interval until stopped.
func (d *driver) rateTicker(k opKey, every int64, done *atomic.Int64, total int64) func() {
	if every <= 0 {
		return func() {}
	}
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(time.Duration(every))
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				d.h.put(rateRec{K: "rate", Inv: d.h.inv, opKey: k, Done: done.Load(), Total: total, T: d.now().UnixNano()})
			}
		}
	}()
	return func() { close(quit); wg.Wait() }
}

// live returns the volumes a measure at cumulative n draws from: those
// holding any of the first n chunks, whose HEAD is neither deleting nor
// deleted (read through the product).
func (d *driver) live(ctx context.Context, n int64) ([]*vol, error) {
	if err := d.ensureKnown(d.volumesFor(n)); err != nil {
		return nil, err
	}
	var out []*vol
	for _, v := range d.vols[:d.volumesFor(n)] {
		h, found, err := v.store.ReadHead(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: HEAD: %w", v.ref.Dir(), err)
		}
		if !found {
			return nil, fmt.Errorf("%s: no HEAD", v.ref.Dir())
		}
		if h.State == layout.StateDeleting || h.State == layout.StateDeleted {
			continue
		}
		v.keys = min(d.perVol, n-int64(v.k)*d.perVol)
		out = append(out, v)
	}
	return out, nil
}

// ensureKnown builds the volume handles 0..v-1 without writing anything.
func (d *driver) ensureKnown(v int) error {
	for k := len(d.vols); k < v; k++ {
		ref := d.volumeRef(k)
		st, err := d.cat.Store(ref)
		if err != nil {
			return err
		}
		d.vols = append(d.vols, &vol{k: k, ref: ref, root: path.Join(d.base, ref.Dir()), store: st})
	}
	return nil
}

// measureOpts are one measure point's parameters.
type measureOpts struct {
	point      string
	n          int64
	concs      []int
	lookups    int
	updatesVol int
	staleEvery int
	listPages  int
	listFull   int
	rng        *rand.Rand
}

// measure runs, at the current N: lookups (K uniform random keys over every
// live chunk) at each concurrency; HEAD conditional updates at each
// concurrency (read the gen, write gen+1; at c = 1 every staleEvery-th is
// sent stale and must be refused; at c > 1 the writers race on the HEADs and
// a lost CAS is a refusal, counted); then list pages and full shards at c = 1.
func (d *driver) measure(ctx context.Context, o measureOpts) error {
	vols, err := d.live(ctx, o.n)
	if err != nil {
		return err
	}
	if len(vols) == 0 {
		return errors.New("measure: no live volume")
	}
	var total int64
	for _, v := range vols {
		total += v.keys
	}
	pick := func() (*vol, uint64) {
		g := o.rng.Int64N(total)
		for _, v := range vols {
			if g < v.keys {
				return v, uint64(g)
			}
			g -= v.keys
		}
		panic("unreachable")
	}
	for _, c := range o.concs {
		k := opKey{Op: opStat, Phase: "measure", Point: o.point, N: o.n, C: c}
		type job struct {
			v   *vol
			idx uint64
		}
		jobs := make([]job, o.lookups)
		for i := range jobs {
			jobs[i].v, jobs[i].idx = pick()
		}
		flush := d.collect()
		d.parallel(ctx, c, len(jobs), func(i int) { d.statOne(ctx, k, jobs[i].v, jobs[i].idx) })
		flush()
	}
	for _, c := range o.concs {
		k := opKey{Op: opUpdateHead, Phase: "measure", Point: o.point, N: o.n, C: c}
		rk := opKey{Op: opReadHead, Phase: "measure", Point: o.point, N: o.n, C: c}
		n := o.updatesVol * len(vols)
		var seq atomic.Int64
		flush := d.collect()
		d.parallel(ctx, c, n, func(i int) {
			v := vols[i%len(vols)]
			h, ro := d.readHeadOne(ctx, rk, v)
			if ro != outOK {
				return
			}
			stale := c == 1 && o.staleEvery > 0 && seq.Add(1)%int64(o.staleEvery) == 0 && h.Gen >= 2
			d.updateOne(ctx, k, v, h, stale)
		})
		flush()
	}
	k := opKey{Op: opList, Phase: "measure", Point: o.point, N: o.n, C: 1}
	flush := d.collect()
	for i := 0; i < o.listPages+o.listFull && ctx.Err() == nil; i++ {
		v := vols[o.rng.IntN(len(vols))]
		shard := uint64(o.rng.Int64N((v.keys + layout.ShardSize - 1) / layout.ShardSize))
		d.listOne(ctx, k, v, shard, i >= o.listPages)
	}
	flush()
	return ctx.Err()
}

// parallel runs n operations on c workers.
func (d *driver) parallel(ctx context.Context, c, n int, op func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < c; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				op(i)
			}
		}()
	}
	for i := 0; i < n && ctx.Err() == nil; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// noMaster is the delete authority without a blockmaster (the ruling: no
// master in M1). The product's delete asks its authority to reserve the
// volume and to confirm no live lease; with no master there is no lease and
// nothing to reserve, so both answer yes. Everything else (HEAD deleting,
// the listing, each conditional object delete, HEAD deleted) is the
// product's layout.DeleteVolume.
type noMaster struct{}

func (noMaster) Reserve(context.Context) error     { return nil }
func (noMaster) NoLiveLease(context.Context) error { return nil }

// deleteVolume deletes volume k through BCatalog.DeleteVolume, in sweeps as
// the product's ops chunk volume-delete runs it: a sweep that ends on a
// transient error is run again while sweeps make progress within bound.
func (d *driver) deleteVolume(ctx context.Context, point string, k int, bound time.Duration, rateNs int64) error {
	if err := d.ensureKnown(k + 1); err != nil {
		return err
	}
	v := d.vols[k]
	key := opKey{Op: opDeleteVolume, Phase: "delete", Point: point, C: 1}
	var done, total atomic.Int64
	sub := newSubHists()
	stop := d.rateTicker(key, rateNs, &done, 0)
	defer stop()
	start := d.now()
	last := start
	var err error
	for {
		id, t0 := d.begin(key, v.ref.Dir(), "")
		p := &probe{hists: sub}
		var swept atomic.Int64
		_, err = d.cat.DeleteVolume(withProbe(ctx, p), v.ref, noMaster{}, func(pr layout.DeleteProgress) {
			if pr.Object == "" {
				total.Store(int64(len(pr.Objects)))
				return
			}
			if pr.Done {
				done.Add(1)
				swept.Add(1)
			}
		})
		o, r := classify(err)
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: key, Volume: v.ref.Dir(), Outcome: o, Reason: r, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Entries: int(swept.Load()), Err: errText(err)})
		if swept.Load() > 0 {
			last = d.now()
		}
		if err == nil || ctx.Err() != nil || !transient(err) || d.now().Sub(last) >= bound {
			break
		}
	}
	wall := d.now().Sub(start).Nanoseconds()
	d.h.put(rateRec{K: "rate", Inv: d.h.inv, opKey: key, Done: done.Load(), Total: total.Load(), T: d.now().UnixNano()})
	sub.mu.Lock()
	for m, hh := range sub.m {
		d.h.put(histRec{K: "hist", Inv: d.h.inv, opKey: key, Field: m, Count: hh.n, Buckets: hh.buckets(), Out: sub.o[m]})
	}
	sub.mu.Unlock()
	o, _ := classify(err)
	var ok, unk int64
	if o == outOK {
		ok = 1
	} else {
		unk = 1
	}
	d.h.put(sumRec{K: "sum", Inv: d.h.inv, opKey: key, Field: "objects", Count: done.Load(), OK: ok, Unknown: unk, WallNs: wall, Source: "rate"})
	return err
}

func grpcCode(err error) codes.Code { return status.Code(err) }

// transient is the product CLI's retry rule for a delete sweep
// (cmd/sw-block/chunk_volume_delete.go): a deadline or an unavailable filer.
func transient(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || grpcCode(err) == codes.DeadlineExceeded || grpcCode(err) == codes.Unavailable
}
