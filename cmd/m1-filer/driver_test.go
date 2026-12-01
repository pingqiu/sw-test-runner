package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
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
	t.Helper()
	var out bytes.Buffer
	h := newHistory(&out, nil)
	d, err := newDriver(h, f, &memBlobs{}, testBase, "seed-1", perVol)
	if err != nil {
		t.Fatal(err)
	}
	return d, &out
}

// records parses the history, every line one JSON object with a kind.
func records(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("history line %q: %v", sc.Text(), err)
		}
		if m["k"] == nil {
			t.Fatalf("history line without a kind: %s", sc.Text())
		}
		out = append(out, m)
	}
	return out
}

func completes(t *testing.T, b []byte) []cplRec {
	t.Helper()
	var out []cplRec
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"k":"cpl"`)) {
			continue
		}
		var c cplRec
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatal(err)
		}
		if c.Op == opCreateVolume {
			continue
		}
		out = append(out, c)
	}
	return out
}

func sums(t *testing.T, b []byte) []sumRec {
	t.Helper()
	var out []sumRec
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"k":"sum"`)) {
			continue
		}
		var s sumRec
		if err := json.Unmarshal(line, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// Red: the key of a created entry is the product's layout: the volume's
// directory is layout.VolumeDir(name, id) under the base, the chunk is
// pool/<index/10000>/<index>-<sha256 of its bytes> (layout.NameChunk(..).Path()),
// and the product's own Stat finds it there. Index 12345 lies in shard 1, and
// the name's suffix is the payload's SHA-256, checked here by hand.
func TestCreatedEntryKeyIsTheProductLayout(t *testing.T) {
	mem := chunkstore.NewMemFiler()
	d, _ := testDriver(t, mem, 20000)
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
	v := d.vols[0]
	if want := path.Join(testBase, layout.VolumeDir("m1v0", volumeID("seed-1", 0))); v.root != want {
		t.Fatalf("volume root %s, want %s", v.root, want)
	}
	for _, idx := range []uint64{0, 12345} {
		data := payload(v.ref.ID, idx)
		sum := sha256.Sum256(data)
		name := strconv.FormatUint(idx, 10) + "-" + hex.EncodeToString(sum[:])
		dir := path.Join(v.root, "pool", strconv.FormatUint(idx/10000, 10))
		if want := layout.NameChunk(idx, data).Path(); chunkRel(v.ref.ID, idx) != want {
			t.Errorf("chunk %d: key %s, the product's %s", idx, chunkRel(v.ref.ID, idx), want)
		}
		e, err := mem.LookupEntry(ctx, dir, name)
		if err != nil {
			t.Errorf("chunk %d: no entry at %s/%s: %v", idx, dir, name, err)
			continue
		}
		if len(e.Chunks) != 1 || e.Attributes.GetFileSize() != uint64(len(data)) {
			t.Errorf("chunk %d: entry is not one needle of the payload: %+v", idx, e)
		}
		if _, found, err := v.store.Stat(ctx, path.Join("pool", strconv.FormatUint(idx/10000, 10), name)); err != nil || !found {
			t.Errorf("chunk %d: the product's Stat: found %v, %v", idx, found, err)
		}
		if n, err := layout.ParseChunkName(name); err != nil || n.Index != idx {
			t.Errorf("chunk %d: name %s does not parse as the product's: %v", idx, name, err)
		}
	}
}

// staleBlindFiler accepts every update, whatever its expected attributes:
// a filer that does not honour expected_extended.
type staleBlindFiler struct{ *chunkstore.MemFiler }

func (f staleBlindFiler) UpdateEntry(ctx context.Context, dir string, e *filerpb.Entry, _ map[string][]byte) error {
	return f.MemFiler.UpdateEntry(ctx, dir, e, nil)
}

// Red: at c = 1 every stale-every-th HEAD update is sent with gen-1. On the
// product's filer semantics (MemFiler) it is refused, a precondition, and the
// other updates succeed; on a filer that ignores the condition the stale
// update's acceptance is recorded as a violation and counted in the summary.
func TestStaleGenUpdateIsRefused(t *testing.T) {
	for _, blind := range []bool{false, true} {
		var f chunkstore.Filer = chunkstore.NewMemFiler()
		if blind {
			f = staleBlindFiler{f.(*chunkstore.MemFiler)}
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

// Red: every summary's percentiles are the nearest-rank percentiles of the
// raw completions it covers (same op, variant, phase, point, n, c), recomputed
// here from the cpl records alone, and its counts are theirs. Durations come
// from a clock that steps by a known amount so the values are distinct.
func TestSummaryPercentilesAreRecomputedFromTheSamples(t *testing.T) {
	d, out := testDriver(t, chunkstore.NewMemFiler(), 300)
	var mu sync.Mutex
	var tick int64
	d.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		tick += 7 + tick%13
		return time.Unix(0, tick)
	}
	ctx := context.Background()
	if err := d.fill(ctx, fillOpts{point: "f", target: 600, c: 3, sample: 250}); err != nil {
		t.Fatal(err)
	}
	if err := d.measure(ctx, measureOpts{point: "m", n: 600, concs: []int{1, 4}, lookups: 333, updatesVol: 101, staleEvery: 7, listPages: 9, listFull: 3, rng: rand.New(rand.NewPCG(3, 4))}); err != nil {
		t.Fatal(err)
	}
	if err := d.h.flush(); err != nil {
		t.Fatal(err)
	}
	raw := map[opKey][]int64{}
	sub := map[string][]int64{}
	counts := map[opKey][3]int64{}
	for _, c := range completes(t, out.Bytes()) {
		raw[c.opKey] = append(raw[c.opKey], c.Dur)
		per := map[string]int64{}
		for _, s := range c.Sub {
			per[s.M] += s.Ns
		}
		for m, ns := range per {
			sub[fmt.Sprint(c.opKey, m)] = append(sub[fmt.Sprint(c.opKey, m)], ns)
		}
		n := counts[c.opKey]
		n[map[string]int{outOK: 0, outRefused: 1, outUnknown: 2}[c.Outcome]]++
		counts[c.opKey] = n
	}
	ss := sums(t, out.Bytes())
	seen := map[opKey]bool{}
	for _, s := range ss {
		samples := raw[s.opKey]
		if s.Field != "dur_ns" {
			samples = sub[fmt.Sprint(s.opKey, s.Field)]
		} else {
			seen[s.opKey] = true
		}
		if int64(len(samples)) != s.Count {
			t.Errorf("%+v %s: summary count %d, %d raw samples", s.opKey, s.Field, s.Count, len(samples))
			continue
		}
		sorted := append([]int64(nil), samples...)
		sort.Slice(sorted, func(a, b int) bool { return sorted[a] < sorted[b] })
		rank := func(q float64) int64 {
			// nearest rank, 1-based: the smallest value with at least q of the samples at or below it
			for i, v := range sorted {
				if float64(i+1) >= q*float64(len(sorted))-1e-9 {
					return v
				}
			}
			return sorted[len(sorted)-1]
		}
		for name, got := range map[string]*int64{"p50": s.P50, "p99": s.P99, "p99.9": s.P999} {
			want := rank(map[string]float64{"p50": 0.5, "p99": 0.99, "p99.9": 0.999}[name])
			if got == nil || *got != want {
				t.Errorf("%+v %s %s: summary %v, recomputed %d", s.opKey, s.Field, name, deref(got), want)
			}
		}
		if c := counts[s.opKey]; s.OK != c[0] || s.Refused != c[1] || s.Unknown != c[2] {
			t.Errorf("%+v: summary ok/refused/unknown %d/%d/%d, raw %v", s.opKey, s.OK, s.Refused, s.Unknown, c)
		}
	}
	for k := range raw {
		if !seen[k] {
			t.Errorf("%+v: raw completions with no summary", k)
		}
	}
	if len(ss) < 10 {
		t.Fatalf("only %d summaries", len(ss))
	}
}

func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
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
	if err := d.fill(ctx, fillOpts{point: "a", target: 2500, c: 4, sample: 0}); err != nil {
		t.Fatal(err)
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
	d3, out3 := testDriver(t, ff, 1000)
	if err := d3.fill(ctx, fillOpts{point: "c", target: 2500, c: 4, sample: 0}); err != nil {
		t.Fatal(err)
	}
	if ff.creates != 0 {
		t.Fatalf("a fill to a reached target created %d", ff.creates)
	}
	for g := int64(0); g < 2500; g++ {
		v := d3.vols[g/1000]
		if _, found, err := v.store.Stat(ctx, chunkRel(v.ref.ID, uint64(g%1000))); err != nil || !found {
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
		if r["k"] == "count" {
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

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // the product's HEAD-write log lines
	os.Exit(m.Run())
}

// The delete phase runs the product's volume delete (no master: the
// noMaster authority) over one volume: every chunk of it is removed through
// the product's DeleteEntry, its HEAD ends deleted, the rate record counts
// every object, and a measure afterwards draws only from the remaining
// volumes (their chunks all found).
func TestDeleteOneVolumeThenMeasureTheRest(t *testing.T) {
	f := newDirFiler()
	d, out := testDriver(t, f, 500)
	ctx := context.Background()
	if err := d.fill(ctx, fillOpts{point: "f", target: 1500, c: 4}); err != nil {
		t.Fatal(err)
	}
	if err := d.deleteVolume(ctx, "del", 0, time.Second, 0); err != nil {
		t.Fatal(err)
	}
	h, _, err := d.vols[0].store.ReadHead(ctx)
	if err != nil || h.State != layout.StateDeleted {
		t.Fatalf("volume 0 HEAD state %q, %v; want deleted", h.State, err)
	}
	if es, _ := f.ListEntries(ctx, path.Join(d.vols[0].root, "pool", "0"), "", "", 0); len(es) != 0 {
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
		if c.Volume == d.vols[0].ref.Dir() || c.Outcome != outOK {
			t.Errorf("after the delete: %s on %s: %s %s", c.Op, c.Volume, c.Outcome, c.Err)
		}
	}
}

// The histogram keeps exact counts in buckets of relative width under 1/128,
// and every value lies in its bucket.
func TestHistogramBucketsAreExact(t *testing.T) {
	h := &hdr{}
	vals := []int64{0, 1, 127, 128, 129, 255, 256, 1000, 1001, 123456789, 123456789}
	for _, v := range vals {
		h.add(v)
	}
	var total int64
	for _, b := range h.buckets() {
		total += b[2]
		if b[1] <= b[0] || (b[0] >= hdrSub && float64(b[1]-b[0])/float64(b[0]) > 1.0/128) {
			t.Errorf("bucket %v too wide", b)
		}
	}
	if total != int64(len(vals)) || h.n != total {
		t.Fatalf("counts %d / %d, want %d", total, h.n, len(vals))
	}
	for _, v := range vals {
		lo, hi := hdrBucket(v)
		if v < lo || v >= hi {
			t.Errorf("%d outside its bucket [%d, %d)", v, lo, hi)
		}
	}
}

// The table writer reads this driver's history: a three-point ladder, a
// delete and a measure after it, on the fake filer, then m1-table.py. Every
// row's percentiles are recomputed there from the cpl records and agree with
// the driver's summaries (no "summary disagrees" flag), the exponents are
// fitted over three points, and the delete rate is read.
func TestTableReadsTheDriversHistory(t *testing.T) {
	py := ""
	for _, c := range []string{"python3", "python"} {
		if p, err := exec.LookPath(c); err == nil {
			py = p
			break
		}
	}
	if py == "" {
		t.Skip("no python")
	}
	dir := t.TempDir()
	hp := filepath.Join(dir, "history.jsonl")
	f, err := os.Create(hp)
	if err != nil {
		t.Fatal(err)
	}
	h := newHistory(f, f)
	d, err := newDriver(h, newDirFiler(), &memBlobs{}, testBase, "seed-1", 400)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	tick := time.Now().UnixNano()
	d.now = func() time.Time { // a clock that always moves: durations are never 0
		mu.Lock()
		defer mu.Unlock()
		tick += 1000 + tick%7
		return time.Unix(0, tick)
	}
	ctx := context.Background()
	for _, n := range []int64{300, 600, 900} {
		p := "n" + strconv.FormatInt(n, 10)
		if err := d.fill(ctx, fillOpts{point: p, target: n, c: 4, sample: 100}); err != nil {
			t.Fatal(err)
		}
		if err := d.measure(ctx, measureOpts{point: p, n: n, concs: []int{1, 4}, lookups: 50, updatesVol: 20, staleEvery: 5, listPages: 3, listFull: 1, rng: rand.New(rand.NewPCG(uint64(n), 1))}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.deleteVolume(ctx, "delete", 0, time.Second, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.measure(ctx, measureOpts{point: "postdelete-0m", n: 900, concs: []int{1}, lookups: 50, updatesVol: 5, staleEvery: 1000, listPages: 3, rng: rand.New(rand.NewPCG(9, 9))}); err != nil {
		t.Fatal(err)
	}
	if err := h.close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "t.json")
	if b, err := exec.Command(py, "-I", filepath.Join("..", "..", "scenarios", "m1", "m1-table.py"), hp, "--json", out, "--md", filepath.Join(dir, "t.md")).CombinedOutput(); err != nil {
		t.Fatalf("m1-table.py: %v %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var tab struct {
		Rows []struct {
			Point, Measure string
			C              int
			Count          any
		}
		Fits []struct {
			Measure  string
			C        any
			Stat     string
			Exponent any
		}
		Rates []map[string]any
		Flags []string
	}
	if err := json.Unmarshal(b, &tab); err != nil {
		t.Fatal(err)
	}
	for _, f := range tab.Flags {
		if strings.Contains(f, "summary disagrees") || strings.Contains(f, "VIOLATION") {
			t.Errorf("flag: %s", f)
		}
	}
	found := 0
	for _, r := range tab.Rows {
		if r.Point == "n900" && r.Measure == "lookup" && (r.C == 1 || r.C == 4) {
			if r.Count != float64(50) {
				t.Errorf("n900 lookup c=%d count %v, want 50", r.C, r.Count)
			}
			found++
		}
	}
	if found != 2 {
		t.Errorf("%d n900 lookup rows, want 2", found)
	}
	fitted := false
	for _, f := range tab.Fits {
		if f.Measure == "lookup" && f.C == float64(1) && f.Stat == "p50" {
			_, fitted = f.Exponent.(float64)
		}
	}
	if !fitted {
		t.Error("no lookup c=1 p50 exponent over three ladder points")
	}
	deleted := false
	for _, r := range tab.Rates {
		if r["what"] == "delete" && r["objects"] == float64(400) {
			deleted = true
		}
	}
	if !deleted {
		t.Errorf("no delete rate of 400 objects in %v", tab.Rates)
	}
}

// The run record names the product module the driver was built with (its
// pinned version, from the build), and the env phase writes its records
// with every absent source left out, never 0.
func TestRunRecordNamesTheProductModule(t *testing.T) {
	hp := filepath.Join(t.TempDir(), "h.jsonl")
	var stderr bytes.Buffer
	if code := run([]string{"--phase", "env", "--history", hp, "--seed", "s", "--point", "p"}, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	b, err := os.ReadFile(hp)
	if err != nil {
		t.Fatal(err)
	}
	rs := records(t, b)
	if len(rs) != 3 || rs[0]["k"] != "run" || rs[1]["k"] != "env" || rs[2]["k"] != "env" {
		t.Fatalf("records %v", rs)
	}
	if pm, _ := rs[0]["product_module"].(string); !strings.HasPrefix(pm, productModule+"@v") {
		t.Errorf("product_module %q", pm)
	}
	for _, f := range []string{"filer_rss_kb", "store_bytes", "filer_store", "volume_needles", "weed_version"} {
		if _, ok := rs[1][f]; ok {
			t.Errorf("env field %s present with no source: %v", f, rs[1][f])
		}
	}
	if code := run([]string{"--phase", "fill", "--history", hp, "--seed", "s"}, &stderr); code != 2 {
		t.Errorf("fill without --filer-grpc: exit %d, want 2 (usage)", code)
	}
}
