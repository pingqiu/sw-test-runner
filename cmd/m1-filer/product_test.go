//go:build ignore

// The product side's tests: compiled with product.go inside PRODUCT_SRC by
// scenarios/m1/build-m1filer.sh (test mode), run by product_side_test.go.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/filerpb"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// memBlobs is a fake needle store: Put hands out fids, Get returns them,
// DeleteBlob forgets them.
type memBlobs struct {
	mu   sync.Mutex
	n    int
	m    map[string][]byte
	puts int
	dels int
}

func (b *memBlobs) Put(_ context.Context, data []byte) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string][]byte{}
	}
	b.n++
	b.puts++
	fid := "1," + strconv.Itoa(b.n)
	b.m[fid] = append([]byte(nil), data...)
	return fid, nil
}

func (b *memBlobs) Get(_ context.Context, fid string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.m[fid]
	if !ok {
		return nil, chunkstore.ErrBlobNotFound
	}
	return d, nil
}

func (b *memBlobs) DeleteBlob(_ context.Context, fid string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, fid)
	b.dels++
	return nil
}

const testBase = "/m1"

// dirFiler is the product's MemFiler with the one filer behaviour the
// driver's resume and the product's own BCatalog.listObjects rely on: a
// CreateEntry creates the missing parent directories (as weed's filer does),
// so listing pool/ names the shard directories.
type dirFiler struct{ *chunkstore.MemFiler }

func newDirFiler() dirFiler { return dirFiler{chunkstore.NewMemFiler()} }

func (f dirFiler) CreateEntry(ctx context.Context, dir string, e *filerpb.Entry, oExcl bool) error {
	if err := f.MemFiler.CreateEntry(ctx, dir, e, oExcl); err != nil {
		return err
	}
	for d := dir; d != "/" && d != "."; d = path.Dir(d) {
		_ = f.MemFiler.CreateEntry(ctx, path.Dir(d), &filerpb.Entry{Name: path.Base(d), IsDirectory: true}, true)
	}
	return nil
}

func testDriver(t *testing.T, f chunkstore.Filer, perVol int64) (*driver, *bytes.Buffer) {
	d, _, out := productDriver(t, f, perVol)
	return d, out
}

// productDriver is the driver over the product side (swProduct) on a fake
// filer and fake needles.
func productDriver(t *testing.T, f chunkstore.Filer, perVol int64) (*driver, *swProduct, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	p, err := newSWProduct(f, &memBlobs{}, testBase, "seed-1", perVol)
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDriver(newHistory(&out, nil), p, perVol)
	if err != nil {
		t.Fatal(err)
	}
	return d, p, &out
}

// Red: the key of a created entry is the product's layout: the volume's
// directory is layout.VolumeDir(name, id) under the base, the chunk is
// pool/<index/10000>/<index>-<sha256 of its bytes> (layout.NameChunk(..).Path()),
// and the product's own Stat finds it there. Index 12345 lies in shard 1, and
// the name's suffix is the payload's SHA-256, checked here by hand.
func TestCreatedEntryKeyIsTheProductLayout(t *testing.T) {
	mem := chunkstore.NewMemFiler()
	d, p, _ := productDriver(t, mem, 20000)
	ctx := context.Background()
	if err := d.ensureVolumes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	k := opKey{Op: opCreate, Phase: "fill", Point: "t", N: 1, C: 1}
	for _, g := range []int64{0, 12345} {
		if r := d.createOne(ctx, k, g, false); r.outcome != outOK {
			t.Fatalf("create %d: %s", g, r.outcome)
		}
	}
	id := volumeID("seed-1", 0)
	root := path.Join(testBase, d.vols[0].dir)
	if want := path.Join(testBase, layout.VolumeDir("m1v0", id)); root != want {
		t.Fatalf("volume root %s, want %s", root, want)
	}
	for _, idx := range []uint64{0, 12345} {
		data := payload(id, idx)
		sum := sha256.Sum256(data)
		name := strconv.FormatUint(idx, 10) + "-" + hex.EncodeToString(sum[:])
		dir := path.Join(root, "pool", strconv.FormatUint(idx/10000, 10))
		if want := layout.NameChunk(idx, data).Path(); chunkRel(id, idx) != want || p.ChunkKey(0, idx) != want {
			t.Errorf("chunk %d: key %s, the product's %s", idx, chunkRel(id, idx), want)
		}
		e, err := mem.LookupEntry(ctx, dir, name)
		if err != nil {
			t.Errorf("chunk %d: no entry at %s/%s: %v", idx, dir, name, err)
			continue
		}
		if len(e.Chunks) != 1 || e.Attributes.GetFileSize() != uint64(len(data)) {
			t.Errorf("chunk %d: entry is not one needle of the payload: %+v", idx, e)
		}
		if _, found, err := p.store(0).Stat(ctx, path.Join("pool", strconv.FormatUint(idx/10000, 10), name)); err != nil || !found {
			t.Errorf("chunk %d: the product's Stat: found %v, %v", idx, found, err)
		}
		if n, err := layout.ParseChunkName(name); err != nil || n.Index != idx {
			t.Errorf("chunk %d: name %s does not parse as the product's: %v", idx, name, err)
		}
	}
}

// staleBlindFiler accepts every update, whatever its expected attributes:
// a filer that does not honour expected_extended.
type staleBlindFiler struct{ dirFiler }

func (f staleBlindFiler) UpdateEntry(ctx context.Context, dir string, e *filerpb.Entry, _ map[string][]byte) error {
	return f.dirFiler.UpdateEntry(ctx, dir, e, nil)
}

// Red: at c = 1 every stale-every-th HEAD update is sent with gen-1. On the
// product's filer semantics (MemFiler) it is refused, a precondition, and the
// other updates succeed; on a filer that ignores the condition the stale
// update's acceptance is recorded as a violation and counted in the summary.
func TestStaleGenUpdateIsRefused(t *testing.T) {
	for _, blind := range []bool{false, true} {
		var f chunkstore.Filer = newDirFiler()
		if blind {
			f = staleBlindFiler{newDirFiler()}
		}
		d, out := testDriver(t, f, 100)
		ctx := context.Background()
		if err := d.fill(ctx, fillOpts{point: "f", target: 100, c: 1, sample: 0}); err != nil {
			t.Fatal(err)
		}
		if err := d.measure(ctx, measureOpts{point: "m", n: 100, concs: []int{1}, lookups: 0, updatesVol: 50, staleEvery: 10, rng: rand.New(rand.NewPCG(1, 2))}); err != nil {
			t.Fatal(err)
		}
		if err := d.h.flush(); err != nil {
			t.Fatal(err)
		}
		var stale, staleRefused, violations, normalOK int
		for _, c := range completes(t, out.Bytes()) {
			if c.Op != opUpdateHead {
				continue
			}
			if c.Variant == "stale" {
				stale++
				if c.Outcome == outRefused && c.Reason == "precondition" && !c.Violation && c.Expect == outRefused {
					staleRefused++
				}
				if c.Violation {
					violations++
				}
			} else if c.Outcome == outOK {
				normalOK++
			}
		}
		if stale != 5 {
			t.Fatalf("blind=%v: %d stale updates, want 5 (every 10th of 50)", blind, stale)
		}
		if !blind && (staleRefused != 5 || normalOK != 45) {
			t.Errorf("stale updates refused %d of 5, normal ok %d of 45", staleRefused, normalOK)
		}
		if blind && violations != 5 {
			t.Errorf("a filer accepting stale updates: %d violations recorded, want 5", violations)
		}
		var sv int64 = -1
		for _, s := range sums(t, out.Bytes()) {
			if s.Op == opUpdateHead && s.Variant == "stale" && s.Field == "dur_ns" {
				sv = s.Violations
			}
		}
		if want := map[bool]int64{false: 0, true: 5}[blind]; sv != want {
			t.Errorf("blind=%v: the stale summary counts %d violations, want %d", blind, sv, want)
		}
	}
}

// flakyCreateFiler loses the answer to every create after the first `ok`
// chunk creates (HEAD and VOLUME pass): an interrupted ingest.
type flakyCreateFiler struct {
	dirFiler
	mu      sync.Mutex
	ok      int
	creates int
}

func (f *flakyCreateFiler) CreateEntry(ctx context.Context, dir string, e *filerpb.Entry, oExcl bool) error {
	if strings.Contains(dir, "/pool/") {
		f.mu.Lock()
		f.creates++
		pass := f.ok > 0
		f.ok--
		f.mu.Unlock()
		if !pass {
			return errors.New("chunkstore: create: rpc error: code = Unavailable")
		}
	}
	return f.dirFiler.CreateEntry(ctx, dir, e, oExcl)
}

// Red: the ingest resumes from what a listing finds: a second fill after an
// interrupted one creates exactly the missing chunks (holes included), never
// one already present, and the final store holds every chunk of the target
// across volumes, each found by the product's Stat. A third fill to the same
// target creates nothing.
func TestIngestIsResumable(t *testing.T) {
	ff := &flakyCreateFiler{dirFiler: newDirFiler(), ok: 1300}
	d, out := testDriver(t, ff, 1000)
	ctx := context.Background()
	// the interrupted fill does not establish its target
	if err := d.fill(ctx, fillOpts{point: "a", target: 2500, c: 4, sample: 0}); err == nil {
		t.Fatal("an interrupted fill established its target")
	}
	first := ff.creates
	ff.ok = 1 << 30
	ff.creates = 0
	d2, out2 := testDriver(t, ff, 1000)
	if err := d2.fill(ctx, fillOpts{point: "b", target: 2500, c: 4, sample: 0}); err != nil {
		t.Fatal(err)
	}
	if first != 2500 || ff.creates != 1200 {
		t.Fatalf("first fill created %d chunk entries (want 2500 attempts), the resumed one %d (want the 1200 missing)", first, ff.creates)
	}
	ff.creates = 0
	d3, p3, out3 := productDriver(t, ff, 1000)
	if err := d3.fill(ctx, fillOpts{point: "c", target: 2500, c: 4, sample: 0}); err != nil {
		t.Fatal(err)
	}
	if ff.creates != 0 {
		t.Fatalf("a fill to a reached target created %d", ff.creates)
	}
	for g := int64(0); g < 2500; g++ {
		k := int(g / 1000)
		if _, found, err := p3.store(k).Stat(ctx, chunkRel(volumeID("seed-1", k), uint64(g%1000))); err != nil || !found {
			t.Fatalf("chunk %d missing after the resume: %v", g, err)
		}
	}
	for _, x := range []*driver{d, d2, d3} {
		if err := x.h.flush(); err != nil {
			t.Fatal(err)
		}
	}
	var counted int64
	for _, r := range records(t, out2.Bytes()) {
		if r["k"] == "count" && r["when"] == "before" {
			counted += int64(r["present"].(float64))
		}
	}
	if counted != 1300 {
		t.Errorf("the resumed fill counted %d present by listing, want 1300", counted)
	}
	for i, b := range []*bytes.Buffer{out, out2, out3} {
		for _, r := range records(t, b.Bytes()) {
			if r["k"] == "step" {
				t.Logf("fill %d step: %v", i, r)
			}
		}
	}
}

// The delete phase runs the product's volume delete (no master: the
// noMaster authority) over one volume: every chunk of it is removed through
// the product's DeleteEntry, its HEAD ends deleted, the rate record counts
// every object, and a measure afterwards draws only from the remaining
// volumes (their chunks all found).
func TestDeleteOneVolumeThenMeasureTheRest(t *testing.T) {
	f := newDirFiler()
	d, p, out := productDriver(t, f, 500)
	ctx := context.Background()
	if err := d.fill(ctx, fillOpts{point: "f", target: 1500, c: 4}); err != nil {
		t.Fatal(err)
	}
	if err := d.deleteVolume(ctx, "del", 0, time.Second, 0); err != nil {
		t.Fatal(err)
	}
	h, _, err := p.store(0).ReadHead(ctx)
	if err != nil || h.State != layout.StateDeleted {
		t.Fatalf("volume 0 HEAD state %q, %v; want deleted", h.State, err)
	}
	if es, _ := f.ListEntries(ctx, path.Join(testBase, d.vols[0].dir, "pool", "0"), "", "", 0); len(es) != 0 {
		t.Fatalf("%d chunks left in the deleted volume", len(es))
	}
	if err := d.measure(ctx, measureOpts{point: "after", n: 1500, concs: []int{1}, lookups: 200, updatesVol: 3, staleEvery: 1000, listPages: 5, listFull: 1, rng: rand.New(rand.NewPCG(5, 6))}); err != nil {
		t.Fatal(err)
	}
	if err := d.h.flush(); err != nil {
		t.Fatal(err)
	}
	var done float64
	for _, r := range records(t, out.Bytes()) {
		if r["k"] == "rate" && r["op"] == opDeleteVolume {
			done = r["done"].(float64)
		}
	}
	if done != 500 {
		t.Errorf("delete rate counts %v objects, want 500", done)
	}
	for _, c := range completes(t, out.Bytes()) {
		if c.Point != "after" {
			continue
		}
		if c.Volume == d.vols[0].dir || c.Outcome != outOK {
			t.Errorf("after the delete: %s on %s: %s %s", c.Op, c.Volume, c.Outcome, c.Err)
		}
	}
}
