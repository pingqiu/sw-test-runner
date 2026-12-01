package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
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

// shardSize is the product's pool fan-out (layout.ShardSize): indexes per
// shard directory. product.go checks it equals the product's constant.
const shardSize = 10000

// pageSize is the product's list page (cleaning, verify and the catalog all
// page at 1000).
const pageSize = 1000

type vol struct {
	k    int
	dir  string
	keys int64 // chunks the measure draws from (its share of N)
}

type driver struct {
	h      *history
	p      product
	perVol int64
	vols   []*vol
	now    func() time.Time
	col    *collector // active while a block of operations is summarized
}

func newDriver(h *history, p product, perVol int64) (*driver, error) {
	if perVol <= 0 || perVol > shardSize*1<<20 {
		return nil, fmt.Errorf("per-volume chunk count %d out of range", perVol)
	}
	return &driver{h: h, p: p, perVol: perVol, now: time.Now}, nil
}

// volumesFor is the number of volumes n chunks fill.
func (d *driver) volumesFor(n int64) int { return int((n + d.perVol - 1) / d.perVol) }

// ensureVolumes creates (or finds: the product's create is re-runnable)
// volumes 0..v-1.
func (d *driver) ensureVolumes(ctx context.Context, v int) error {
	for k := len(d.vols); k < v; k++ {
		dir := d.p.VolumeDir(k)
		key := opKey{Op: opCreateVolume, Phase: "volumes", Point: dir, C: 1}
		id, t0 := d.begin(key, dir, "", "")
		a := d.p.CreateVolume(ctx, k)
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: key, Volume: dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: a.Sub, Err: a.Err})
		if a.Outcome != outOK {
			return fmt.Errorf("create volume %s: %s %s", dir, a.Outcome, a.Err)
		}
		d.vols = append(d.vols, &vol{k: k, dir: dir})
	}
	return nil
}

// ensureKnown builds the volume handles 0..v-1 without writing anything.
func (d *driver) ensureKnown(v int) {
	for k := len(d.vols); k < v; k++ {
		d.vols = append(d.vols, &vol{k: k, dir: d.p.VolumeDir(k)})
	}
}

// begin writes an operation's invocation and returns its id and start.
func (d *driver) begin(k opKey, volume, key, authority string) (int64, time.Time) {
	id := d.h.nextID()
	t0 := d.now()
	d.h.put(invRec{K: "inv", Inv: d.h.inv, ID: id, opKey: k, Volume: volume, Key: key, Authority: authority, T: t0.UnixNano()})
	return id, t0
}

type createResult struct {
	outcome string
	dur     int64
	sub     []subRec
}

// createOne creates global chunk g through the product's Create. Sampled
// operations are written to the history as inv and cpl; every one is
// returned for the step's histograms.
func (d *driver) createOne(ctx context.Context, k opKey, g int64, sampled bool) createResult {
	v := d.vols[g/d.perVol]
	idx := uint64(g % d.perVol)
	var id int64
	var t0 time.Time
	if sampled {
		id, t0 = d.begin(k, v.dir, d.p.ChunkKey(v.k, idx), "")
	} else {
		t0 = d.now()
	}
	a := d.p.CreateChunk(ctx, v.k, idx)
	dur := d.now().Sub(t0).Nanoseconds()
	if sampled {
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: dur, T: d.now().UnixNano(), Sub: a.Sub, Err: a.Err})
	}
	return createResult{outcome: a.Outcome, dur: dur, sub: a.Sub}
}

// readHeadOne reads a volume's HEAD.
func (d *driver) readHeadOne(ctx context.Context, k opKey, v *vol) (headView, string) {
	id, t0 := d.begin(k, v.dir, "HEAD", "")
	h, a := d.p.ReadHead(ctx, v.k)
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: a.Sub, Gen: h.Gen, Err: a.Err})
	return h, a.Outcome
}

// updateOne writes HEAD conditionally on gen h.Gen (and the volume id),
// writing gen+1. A stale update sends gen-1 and must be refused: if it is
// not, the completion is marked a violation (a result, recorded, never
// retried).
func (d *driver) updateOne(ctx context.Context, k opKey, v *vol, h headView, stale bool) string {
	expected := h.Gen
	if stale {
		k.Variant = "stale"
		expected = h.Gen - 1
	}
	id, t0 := d.begin(k, v.dir, "HEAD", "")
	a := d.p.UpdateHead(ctx, v.k, h, expected)
	rec := cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: a.Sub, Gen: expected, Err: a.Err}
	if stale {
		rec.Expect = outRefused
		rec.Violation = a.Outcome == outOK
	}
	d.complete(rec)
	return a.Outcome
}

// statOne looks one chunk up (LookupDirectoryEntry).
func (d *driver) statOne(ctx context.Context, k opKey, v *vol, idx uint64) string {
	id, t0 := d.begin(k, v.dir, d.p.ChunkKey(v.k, idx), "")
	a := d.p.StatChunk(ctx, v.k, idx)
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: a.Sub, Err: a.Err})
	return a.Outcome
}

// listOne lists one pool shard: its first page (full false), or every page
// until a short one (full true).
func (d *driver) listOne(ctx context.Context, k opKey, v *vol, shard uint64, full bool) string {
	k.Variant = "page"
	if full {
		k.Variant = "full"
	}
	id, t0 := d.begin(k, v.dir, "pool/"+strconv.FormatUint(shard, 10), "")
	var subs []subRec
	after, entries, pages := "", 0, 0
	var a answer
	for {
		var names []listed
		names, a = d.p.ListShard(ctx, v.k, shard, after, pageSize)
		subs = append(subs, a.Sub...)
		if a.Outcome != outOK {
			break
		}
		pages++
		entries += len(names)
		if !full || len(names) < pageSize {
			break
		}
		after = names[len(names)-1].Name
	}
	d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: k, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Sub: subs, Entries: entries, Pages: pages, Err: a.Err})
	return a.Outcome
}

// present lists a volume's pool as the product does (the shard directories,
// then each shard in pages of 1000) and returns the indexes found, as a
// bitmap of perVol bits.
func (d *driver) present(ctx context.Context, v *vol, when string) ([]uint64, int64, error) {
	t0 := d.now()
	bits := make([]uint64, (d.perVol+63)/64)
	var n int64
	pages := 0
	var shards []uint64
	after := ""
	for {
		names, a := d.p.ListShards(ctx, v.k, after, pageSize)
		if a.Outcome != outOK {
			return nil, 0, fmt.Errorf("list %s/pool: %s %s", v.dir, a.Outcome, a.Err)
		}
		pages++
		for _, name := range names {
			s, err := strconv.ParseUint(name, 10, 64)
			if err != nil {
				return nil, 0, fmt.Errorf("%s: pool entry %q is not a shard directory", v.dir, name)
			}
			shards = append(shards, s)
		}
		if len(names) < pageSize {
			break
		}
		after = names[len(names)-1]
	}
	for _, s := range shards {
		after := ""
		for {
			names, a := d.p.ListShard(ctx, v.k, s, after, pageSize)
			if a.Outcome != outOK {
				return nil, 0, fmt.Errorf("list %s/pool/%d: %s %s", v.dir, s, a.Outcome, a.Err)
			}
			pages++
			for _, c := range names {
				if int64(c.Index) >= d.perVol {
					return nil, 0, fmt.Errorf("%s: chunk %s past the per-volume count %d (another run's seed?)", v.dir, c.Name, d.perVol)
				}
				if !c.Ours {
					return nil, 0, fmt.Errorf("%s: chunk %s is not this run's content", v.dir, c.Name)
				}
				if bits[c.Index/64]&(1<<(c.Index%64)) == 0 {
					bits[c.Index/64] |= 1 << (c.Index % 64)
					n++
				}
			}
			if len(names) < pageSize {
				break
			}
			after = names[len(names)-1].Name
		}
	}
	d.h.put(countRec{K: "count", Inv: d.h.inv, Volume: v.dir, When: when, Present: n, Shards: len(shards), Pages: pages, Dur: d.now().Sub(t0).Nanoseconds()})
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
		b, n, err := d.present(ctx, v, "before")
		if err != nil {
			return fmt.Errorf("fill: count %s: %w", v.dir, err)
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
	if err := ctx.Err(); err != nil {
		d.h.put(stepRec{K: "step", Inv: d.h.inv, Point: o.point, Target: o.target, Present: present, Attempted: attempted,
			OK: outs[outOK], Refused: outs[outRefused], Unknown: outs[outUnknown], C: o.c, WallNs: wall, PresentAfter: -1})
		return err
	}
	// The target's occupancy, counted by listing as the resume counts: every
	// volume this step created into is listed again. Only a whole target is
	// established; a failed create stays a diagnostic (its cpl, the
	// histogram's outcomes) and is never retried here.
	var after int64
	for i, v := range d.vols[:d.volumesFor(o.target)] {
		touched := false
		for g := int64(i) * d.perVol; g < min(o.target, int64(i+1)*d.perVol); g++ {
			if idx := g % d.perVol; have[i][idx/64]&(1<<(idx%64)) == 0 {
				touched = true
				break
			}
		}
		if touched {
			b, _, err := d.present(ctx, v, "after")
			if err != nil {
				return fmt.Errorf("fill: count %s after the step: %w", v.dir, err)
			}
			have[i] = b
		}
		for g := int64(i) * d.perVol; g < min(o.target, int64(i+1)*d.perVol); g++ {
			if idx := g % d.perVol; have[i][idx/64]&(1<<(idx%64)) != 0 {
				after++
			}
		}
	}
	est := after == o.target
	d.h.put(stepRec{K: "step", Inv: d.h.inv, Point: o.point, Target: o.target, Present: present, Attempted: attempted,
		OK: outs[outOK], Refused: outs[outRefused], Unknown: outs[outUnknown], C: o.c, WallNs: wall, PresentAfter: after, Established: est})
	if !est {
		return fmt.Errorf("fill to N=%d not established: %d present after the step (ok %d, refused %d, unknown %d)",
			o.target, after, outs[outOK], outs[outRefused], outs[outUnknown])
	}
	return nil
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
	d.ensureKnown(d.volumesFor(n))
	var out []*vol
	for _, v := range d.vols[:d.volumesFor(n)] {
		h, a := d.p.ReadHead(ctx, v.k)
		if a.Outcome != outOK {
			return nil, fmt.Errorf("%s: HEAD: %s %s %s", v.dir, a.Outcome, a.Reason, a.Err)
		}
		if h.State == stateDeleting || h.State == stateDeleted {
			continue
		}
		v.keys = min(d.perVol, n-int64(v.k)*d.perVol)
		out = append(out, v)
	}
	return out, nil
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
		shard := uint64(o.rng.Int64N((v.keys + shardSize - 1) / shardSize))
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

// deleteVolume deletes volume k through the product's volume delete, in
// sweeps as the product's ops chunk volume-delete runs it: a sweep that
// ends on a transient error is run again while sweeps make progress within
// bound. Every sweep's invocation names the delete's authority (the
// stand-in: no master).
func (d *driver) deleteVolume(ctx context.Context, point string, k int, bound time.Duration, rateNs int64) error {
	d.ensureKnown(k + 1)
	v := d.vols[k]
	key := opKey{Op: opDeleteVolume, Phase: "delete", Point: point, C: 1}
	var done, total atomic.Int64
	sub := newSubHists()
	stop := d.rateTicker(key, rateNs, &done, 0)
	defer stop()
	start := d.now()
	last := start
	var a answer
	for {
		id, t0 := d.begin(key, v.dir, "", d.p.Authority())
		var swept atomic.Int64
		var transient bool
		a, transient = d.p.DeleteVolume(ctx, v.k, func(objects int, ok bool) {
			if !ok {
				total.Store(int64(objects))
				return
			}
			done.Add(1)
			swept.Add(1)
		}, sub.add)
		d.complete(cplRec{K: "cpl", Inv: d.h.inv, ID: id, opKey: key, Volume: v.dir, Outcome: a.Outcome, Reason: a.Reason, Dur: d.now().Sub(t0).Nanoseconds(), T: d.now().UnixNano(), Entries: int(swept.Load()), Err: a.Err})
		if swept.Load() > 0 {
			last = d.now()
		}
		if a.Outcome == outOK || ctx.Err() != nil || !transient || d.now().Sub(last) >= bound {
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
	var ok, unk int64
	if a.Outcome == outOK {
		ok = 1
	} else {
		unk = 1
	}
	d.h.put(sumRec{K: "sum", Inv: d.h.inv, opKey: key, Field: "objects", Count: done.Load(), OK: ok, Unknown: unk, WallNs: wall, Source: "rate"})
	if a.Outcome != outOK {
		return fmt.Errorf("delete %s: %s %s", v.dir, a.Outcome, a.Err)
	}
	return nil
}

// subHists aggregates sub-call durations by method, exact counts per bucket.
type subHists struct {
	mu sync.Mutex
	m  map[string]*hdr
	o  map[string]map[string]int64
}

func newSubHists() *subHists {
	return &subHists{m: map[string]*hdr{}, o: map[string]map[string]int64{}}
}

func (s *subHists) add(method string, ns int64, outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.m[method]
	if !ok {
		h = &hdr{}
		s.m[method] = h
		s.o[method] = map[string]int64{}
	}
	h.add(ns)
	s.o[method][outcome]++
}

// probe reads volume 0's HEAD, retried until the filer answers (a restarted
// filer), within bound: read only, every attempt an operation in the
// history.
func (d *driver) probe(ctx context.Context, point string, bound time.Duration) error {
	d.ensureKnown(1)
	k := opKey{Op: opReadHead, Phase: "probe", Point: point, C: 1}
	end := d.now().Add(bound)
	for {
		if _, o := d.readHeadOne(ctx, k, d.vols[0]); o == outOK {
			return nil
		}
		if d.now().After(end) || ctx.Err() != nil {
			return errors.New("probe: the filer never answered a HEAD read")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ready creates volume 0 and its first chunk, each retried until the store
// answers (the filer and the volume server may still be joining the
// master). Every attempt is an operation in the history; a refusal of the
// chunk (it exists: a resumed run) is ready too.
func (d *driver) ready(ctx context.Context, bound time.Duration) error {
	end := d.now().Add(bound)
	for {
		err := d.ensureVolumes(ctx, 1)
		if err == nil {
			break
		}
		if d.now().After(end) || ctx.Err() != nil {
			return fmt.Errorf("ready: %w", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	k := opKey{Op: opCreate, Phase: "ready", Point: "ready", N: 1, C: 1}
	for {
		r := d.createOne(ctx, k, 0, true)
		if r.outcome != outUnknown {
			return nil
		}
		if d.now().After(end) || ctx.Err() != nil {
			return errors.New("ready: the store never answered a create")
		}
		time.Sleep(500 * time.Millisecond)
	}
}
