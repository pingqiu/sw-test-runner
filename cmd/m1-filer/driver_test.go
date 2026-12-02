package main

// The runner's own tests of the driver: the product-free half, over a fake
// port (fake_test.go). The product side's tests are product_test.go and
// outcome_test.go, run inside PRODUCT_SRC (product_side_test.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testDriver(t *testing.T, p product, perVol int64) (*driver, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	d, err := newDriver(newHistory(&out, nil), p, perVol)
	if err != nil {
		t.Fatal(err)
	}
	return d, &out
}

// Red: at c = 1 every stale-every-th HEAD update is sent with gen-1. Refused
// by the store, it is recorded refused with expect refused; accepted (a
// store ignoring the condition), it is recorded a violation and counted in
// the summary.
func TestStaleGenUpdateViolationIsRecorded(t *testing.T) {
	for _, blind := range []bool{false, true} {
		f := newFake()
		f.blind = blind
		d, out := testDriver(t, f, 100)
		ctx := context.Background()
		if err := d.fill(ctx, fillOpts{point: "f", target: 100, c: 1}); err != nil {
			t.Fatal(err)
		}
		if err := d.measure(ctx, measureOpts{point: "m", n: 100, concs: []int{1}, updatesVol: 50, staleEvery: 10, rng: rand.New(rand.NewPCG(1, 2))}); err != nil {
			t.Fatal(err)
		}
		if err := d.h.flush(); err != nil {
			t.Fatal(err)
		}
		var stale, refused, violations int
		for _, c := range completes(t, out.Bytes()) {
			if c.Op == opUpdateHead && c.Variant == "stale" {
				stale++
				if c.Outcome == outRefused && c.Expect == outRefused && !c.Violation {
					refused++
				}
				if c.Violation {
					violations++
				}
			}
		}
		if stale != 5 || (!blind && refused != 5) || (blind && violations != 5) {
			t.Fatalf("blind=%v: %d stale, %d refused, %d violations", blind, stale, refused, violations)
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
// raw samples it covers (same op, variant, phase, point, n, c, and one
// outcome: an operation's own, or a sub-call's own, per call), recomputed
// here from the cpl records alone, and its counts are theirs. Durations come
// from a clock that steps by a known amount so the values are distinct.
func TestSummaryPercentilesAreRecomputedFromTheSamples(t *testing.T) {
	// Seeded refusals: three HEAD updates of the c = 1 pass are refused
	// whatever their gen, so the plain update has two outcomes in every run
	// (a race between the c = 4 writers is not something to rely on).
	f := newFake()
	f.refuseUpd = map[int]bool{5: true, 11: true, 23: true}
	d, out := testDriver(t, f, 300)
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
	// Review item 4: one distribution per outcome. The operation's
	// durations by its outcome; each sub-call per call, by its own outcome.
	type key struct {
		k       opKey
		field   string
		outcome string
	}
	raw := map[key][]int64{}
	outcomes := map[opKey]map[string]bool{}
	for _, c := range completes(t, out.Bytes()) {
		raw[key{c.opKey, "dur_ns", c.Outcome}] = append(raw[key{c.opKey, "dur_ns", c.Outcome}], c.Dur)
		if outcomes[c.opKey] == nil {
			outcomes[c.opKey] = map[string]bool{}
		}
		outcomes[c.opKey][c.Outcome] = true
		for _, s := range c.Sub {
			raw[key{c.opKey, s.M, s.O}] = append(raw[key{c.opKey, s.M, s.O}], s.Ns)
		}
	}
	ss := sums(t, out.Bytes())
	seen := map[key]bool{}
	mixed := 0
	for _, s := range ss {
		kk := key{s.opKey, s.Field, s.Outcome}
		seen[kk] = true
		samples := raw[kk]
		if s.Outcome == "" || int64(len(samples)) != s.Count {
			t.Errorf("%+v %s outcome %q: summary count %d, %d raw samples of that outcome", s.opKey, s.Field, s.Outcome, s.Count, len(samples))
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
				t.Errorf("%+v %s %s %s: summary %v, recomputed %d", s.opKey, s.Field, s.Outcome, name, deref(got), want)
			}
		}
		if s.Field == "dur_ns" {
			want := map[string][3]int64{outOK: {s.Count, 0, 0}, outRefused: {0, s.Count, 0}, outUnknown: {0, 0, s.Count}}[s.Outcome]
			if [3]int64{s.OK, s.Refused, s.Unknown} != want {
				t.Errorf("%+v %s: ok/refused/unknown %d/%d/%d", s.opKey, s.Outcome, s.OK, s.Refused, s.Unknown)
			}
		}
	}
	for kk := range raw {
		if !seen[kk] {
			t.Errorf("%+v %s %s: raw samples with no summary", kk.k, kk.field, kk.outcome)
		}
	}
	for _, o := range outcomes {
		if len(o) > 1 {
			mixed++
		}
	}
	if mixed == 0 {
		t.Fatal("no operation with two outcomes: the control needs refusals (the stale path, the CAS at c > 1)")
	}
	plain := opKey{Op: opUpdateHead, Phase: "measure", Point: "m", N: 600, C: 1}
	if o := outcomes[plain]; !o[outOK] || !o[outRefused] {
		t.Fatalf("the seeded refusals did not land in the plain c = 1 update: outcomes %v", o)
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

// Red: the ingest resumes from what a listing finds: a second fill after an
// interrupted one creates exactly the missing chunks (holes included),
// never one already present; a third fill to the same target creates
// nothing.
func TestIngestIsResumable(t *testing.T) {
	f := newFake()
	f.okCreates = 1300
	ctx := context.Background()
	d, _ := testDriver(t, f, 1000)
	// the interrupted fill does not establish its target
	if err := d.fill(ctx, fillOpts{point: "a", target: 2500, c: 4}); err == nil {
		t.Fatal("an interrupted fill established its target")
	}
	first := f.creates
	f.okCreates, f.creates = -1, 0
	d2, out2 := testDriver(t, f, 1000)
	if err := d2.fill(ctx, fillOpts{point: "b", target: 2500, c: 4}); err != nil {
		t.Fatal(err)
	}
	if first != 2500 || f.creates != 1200 {
		t.Fatalf("first fill attempted %d (want 2500), the resumed one %d (want the 1200 missing)", first, f.creates)
	}
	f.creates = 0
	d3, _ := testDriver(t, f, 1000)
	if err := d3.fill(ctx, fillOpts{point: "c", target: 2500, c: 4}); err != nil {
		t.Fatal(err)
	}
	if f.creates != 0 {
		t.Fatalf("a fill to a reached target created %d", f.creates)
	}
	for k, v := range f.vols {
		if want := map[int]int{0: 1000, 1: 1000, 2: 500}[k]; len(v.chunks) != want {
			t.Errorf("volume %d holds %d chunks, want %d", k, len(v.chunks), want)
		}
	}
	if err := d2.h.flush(); err != nil {
		t.Fatal(err)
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
}

// The delete phase deletes one volume through the port (every object, its
// HEAD deleted), names the stand-in authority in every sweep's invocation,
// counts every object in its rate record; a measure afterwards draws only
// from the remaining volumes.
func TestDeleteOneVolumeThenMeasureTheRest(t *testing.T) {
	f := newFake()
	d, out := testDriver(t, f, 500)
	ctx := context.Background()
	if err := d.fill(ctx, fillOpts{point: "f", target: 1500, c: 4}); err != nil {
		t.Fatal(err)
	}
	if err := d.deleteVolume(ctx, "del", 0, time.Second, 0); err != nil {
		t.Fatal(err)
	}
	if f.vols[0].state != stateDeleted || len(f.vols[0].chunks) != 0 {
		t.Fatalf("volume 0: state %q, %d chunks", f.vols[0].state, len(f.vols[0].chunks))
	}
	if err := d.measure(ctx, measureOpts{point: "after", n: 1500, concs: []int{1}, lookups: 200, updatesVol: 3, staleEvery: 1000, listPages: 5, listFull: 1, rng: rand.New(rand.NewPCG(5, 6))}); err != nil {
		t.Fatal(err)
	}
	if err := d.h.flush(); err != nil {
		t.Fatal(err)
	}
	var done float64
	invs := 0
	for _, r := range records(t, out.Bytes()) {
		if r["op"] != opDeleteVolume {
			continue
		}
		if r["k"] == "rate" {
			done = r["done"].(float64)
		}
		if r["k"] == "inv" {
			invs++
			if r["authority"] != "stand-in, no master" {
				t.Errorf("delete invocation without the stand-in authority: %v", r)
			}
		}
	}
	if done != 500 || invs != 1 {
		t.Errorf("delete: %v objects in the rate record (want 500), %d invocations", done, invs)
	}
	for _, c := range completes(t, out.Bytes()) {
		if c.Point == "after" && (c.Volume == f.VolumeDir(0) || c.Outcome != outOK) {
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
	// Every phase is one real invocation of the CLI (run record, env,
	// admission, end record), over one fake product kept across them.
	f := newFake()
	f.spin = 2 * time.Microsecond // durations are never 0
	saved := openProduct
	openProduct = func(config) (product, func() error, error) { return f, func() error { return nil }, nil }
	defer func() { openProduct = saved }()
	invoke := func(args ...string) {
		t.Helper()
		var stderr bytes.Buffer
		base := []string{"--history", hp, "--seed", "s", "--filer-grpc", "127.0.0.1:1", "--per-volume", "400", "--rate-every", "0"}
		if code := run(append(base, args...), &stderr); code != 0 {
			t.Fatalf("m1-filer %v: exit %d %s", args, code, stderr.String())
		}
	}
	for _, n := range []int64{300, 600, 900} {
		p, ns := "n"+strconv.FormatInt(n, 10), strconv.FormatInt(n, 10)
		invoke("--phase", "fill", "--point", p, "--target", ns, "--c", "4", "--create-sample", "100")
		invoke("--phase", "measure", "--point", p, "--n", ns, "--concs", "1,4", "--lookups", "50", "--updates-per-volume", "20",
			"--stale-every", "5", "--list-pages", "3", "--list-full", "1", "--rand-seed", ns)
	}
	invoke("--phase", "delete", "--point", "delete", "--volume", "0")
	invoke("--phase", "measure", "--point", "postdelete-0m", "--n", "900", "--concs", "1", "--lookups", "50", "--updates-per-volume", "5",
		"--stale-every", "1000", "--list-pages", "3", "--list-full", "0")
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
		if strings.Contains(f, "summary disagrees") || strings.Contains(f, "VIOLATION") || strings.Contains(f, "not judged") {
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

// The run record names the product the driver was built from ("not
// reported" in the runner's own build, which has none), the env phase writes
// its records with every absent source left out, never 0, and a product
// phase refuses in a build without the product.
func TestRunRecordAndTheRunnerBuild(t *testing.T) {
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
	// an invocation is explicit about its end: run first, end last, ok
	if len(rs) != 4 || rs[0]["k"] != "run" || rs[1]["k"] != "env" || rs[2]["k"] != "env" || rs[3]["k"] != "end" || rs[3]["ok"] != true || rs[3]["inv"] != rs[0]["inv"] {
		t.Fatalf("records %v", rs)
	}
	// The runner's own build has no product: its run record says so.
	if rs[0]["product_sha"] != "not reported" || rs[0]["product_module"] != "not reported" {
		t.Errorf("runner build: product_sha %v, product_module %v", rs[0]["product_sha"], rs[0]["product_module"])
	}
	for _, f := range []string{"filer_rss_kb", "store_bytes", "filer_store", "volume_needles", "weed_version"} {
		if _, ok := rs[1][f]; ok {
			t.Errorf("env field %s present with no source: %v", f, rs[1][f])
		}
	}
	if code := run([]string{"--phase", "fill", "--history", hp, "--seed", "s"}, &stderr); code != 2 {
		t.Errorf("fill without --filer-grpc: exit %d, want 2 (usage)", code)
	}
	stderr.Reset()
	if code := run([]string{"--phase", "fill", "--history", hp, "--seed", "s", "--filer-grpc", "127.0.0.1:1"}, &stderr); code != 1 || !strings.Contains(stderr.String(), "built without the product") {
		t.Errorf("fill in the runner's build: exit %d %s", code, stderr.String())
	}
	b, _ = os.ReadFile(hp)
	rs = records(t, b)
	if last := rs[len(rs)-1]; last["k"] != "end" || last["ok"] != false || !strings.Contains(last["err"].(string), "built without the product") {
		t.Errorf("a failed invocation's end record: %v", last)
	}
}

// probe is read only: it reads volume 0's HEAD until the filer answers,
// each attempt an operation, and creates nothing.
func TestProbeReadsHeadOnly(t *testing.T) {
	f := newFake()
	d, out := testDriver(t, f, 100)
	ctx := context.Background()
	if err := d.ensureVolumes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	creates := f.creates
	if err := d.probe(ctx, "cold", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := d.h.flush(); err != nil {
		t.Fatal(err)
	}
	cs := completes(t, out.Bytes())
	if f.creates != creates || len(cs) != 1 || cs[0].Op != opReadHead || cs[0].Phase != "probe" || cs[0].Outcome != outOK {
		t.Fatalf("probe: %d creates, completions %+v", f.creates-creates, cs)
	}
}
