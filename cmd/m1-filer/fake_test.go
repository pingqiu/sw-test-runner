package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"
)

// fakeProduct is the port without the product, for the runner's own tests:
// a store of volumes (HEAD gen and state, chunk indexes) with the product's
// answers: an exclusive create of an existing chunk is refused (exists), a
// HEAD update at the wrong gen is refused (precondition), unless blind; a
// listing is in name order, paged after a name, as the filer lists.
type fakeProduct struct {
	mu        sync.Mutex
	vols      map[int]*fakeVol
	blind     bool            // accept a stale HEAD update (a filer ignoring the condition)
	okCreates int             // chunk creates that succeed before every later one is lost (unknown); < 0: all
	lose      map[uint64]bool // chunk indexes (of volume 0) whose create is lost: unknown, not stored
	creates   int
	refuseUpd map[int]bool // HEAD updates (1-based, in call order) refused as a precondition whatever their gen: a seeded refusal
	updates   int
	tick      int64
	spin      time.Duration // each call spins this long (durations never 0)
}

type fakeVol struct {
	gen    uint64
	state  string
	chunks map[uint64]bool
}

func newFake() *fakeProduct { return &fakeProduct{vols: map[int]*fakeVol{}, okCreates: -1} }

func (f *fakeProduct) ns() int64 {
	for t0 := time.Now(); time.Since(t0) < f.spin; {
	}
	f.tick++
	return 100 + (f.tick*7919)%997
}

func (f *fakeProduct) VolumeDir(k int) string { return "m1v" + strconv.Itoa(k) + "-fake" }

func fakeName(idx uint64) string { return strconv.FormatUint(idx, 10) + "-fake" }

func (f *fakeProduct) ChunkKey(k int, idx uint64) string {
	return fmt.Sprintf("pool/%d/%s", idx/shardSize, fakeName(idx))
}

func (f *fakeProduct) Authority() string { return "stand-in, no master" }

func (f *fakeProduct) sub(m, o, r string) []subRec { return []subRec{{M: m, Ns: f.ns(), O: o, R: r}} }

func (f *fakeProduct) CreateVolume(_ context.Context, k int) answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vols[k] == nil {
		f.vols[k] = &fakeVol{gen: 1, chunks: map[uint64]bool{}}
	}
	return answer{Outcome: outOK, Sub: f.sub("Filer.CreateEntry", outOK, "")}
}

func (f *fakeProduct) CreateChunk(_ context.Context, k int, idx uint64) answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	put := f.sub("Blobs.Put", outOK, "")
	if f.okCreates == 0 || (k == 0 && f.lose[idx]) {
		return answer{Outcome: outUnknown, Reason: "other", Err: "unavailable", Sub: append(put, f.sub("Filer.CreateEntry", outUnknown, "other")...)}
	}
	if f.okCreates > 0 {
		f.okCreates--
	}
	v := f.vols[k]
	if v.chunks[idx] {
		return answer{Outcome: outRefused, Reason: "exists", Sub: append(put, f.sub("Filer.CreateEntry", outRefused, "exists")...)}
	}
	v.chunks[idx] = true
	return answer{Outcome: outOK, Sub: append(put, f.sub("Filer.CreateEntry", outOK, "")...)}
}

func (f *fakeProduct) StatChunk(_ context.Context, k int, idx uint64) answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v := f.vols[k]; v != nil && v.chunks[idx] {
		return answer{Outcome: outOK, Sub: f.sub("Filer.LookupEntry", outOK, "")}
	}
	return answer{Outcome: outUnknown, Reason: "not_found", Sub: f.sub("Filer.LookupEntry", outUnknown, "not_found")}
}

func (f *fakeProduct) ReadHead(_ context.Context, k int) (headView, answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[k]
	if v == nil {
		return headView{}, answer{Outcome: outUnknown, Reason: "not_found"}
	}
	return headView{Gen: v.gen, State: v.state}, answer{Outcome: outOK, Sub: f.sub("Filer.LookupEntry", outOK, "")}
}

func (f *fakeProduct) UpdateHead(_ context.Context, k int, _ headView, expected uint64) answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[k]
	f.updates++
	if (expected != v.gen && !f.blind) || f.refuseUpd[f.updates] {
		return answer{Outcome: outRefused, Reason: "precondition", Sub: f.sub("Filer.UpdateEntry", outRefused, "precondition")}
	}
	v.gen++
	return answer{Outcome: outOK, Sub: f.sub("Filer.UpdateEntry", outOK, "")}
}

func page(names []string, after string, limit int) []string {
	sort.Strings(names)
	var out []string
	for _, n := range names {
		if n > after && len(out) < limit {
			out = append(out, n)
		}
	}
	return out
}

func (f *fakeProduct) ListShards(_ context.Context, k int, after string, limit int) ([]string, answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var names []string
	for idx := range f.vols[k].chunks {
		if s := strconv.FormatUint(idx/shardSize, 10); !seen[s] {
			seen[s] = true
			names = append(names, s)
		}
	}
	return page(names, after, limit), answer{Outcome: outOK, Sub: f.sub("Filer.ListEntries", outOK, "")}
}

func (f *fakeProduct) ListShard(_ context.Context, k int, shard uint64, after string, limit int) ([]listed, answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for idx := range f.vols[k].chunks {
		if idx/shardSize == shard {
			names = append(names, fakeName(idx))
		}
	}
	var out []listed
	for _, n := range page(names, after, limit) {
		idx, _ := strconv.ParseUint(n[:len(n)-len("-fake")], 10, 64)
		out = append(out, listed{Index: idx, Name: n, Ours: true})
	}
	return out, answer{Outcome: outOK, Sub: f.sub("Filer.ListEntries", outOK, "")}
}

func (f *fakeProduct) DeleteVolume(_ context.Context, k int, progress func(int, bool), sub func(string, int64, string)) (answer, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[k]
	v.state = stateDeleting
	progress(len(v.chunks), false)
	for idx := range v.chunks {
		sub("Filer.DeleteEntry", f.ns(), outOK)
		delete(v.chunks, idx)
		progress(0, true)
	}
	v.state = stateDeleted
	return answer{Outcome: outOK}, false
}
