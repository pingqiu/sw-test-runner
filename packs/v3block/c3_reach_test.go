package v3block

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// blockStore is a correct product's blocks behind the fakes: each volume's
// content by lba, each snapshot's, recorded in the shapes the declared
// actions record (product/actions.json: a write's lba and sha256, one read
// record per lba with the sha256 it read, a restore under its target with
// its source and snapshot), so the data checkers can judge a fake run.
type blockStore struct {
	mu    sync.Mutex
	data  map[string]map[string]string // volume -> lba -> sha256
	snaps map[string]map[string]string // volume|snapshot -> its content
}

func newBlockStore() *blockStore {
	return &blockStore{data: map[string]map[string]string{}, snaps: map[string]map[string]string{}}
}

// zeroBlock is the sha256 of a block never written (4096 zero bytes, the
// checkers' ZERO).
var zeroBlock = func() string { s := sha256.Sum256(make([]byte, 4096)); return hex.EncodeToString(s[:]) }()

// blockSHA is the content a write of lba in round writes on vol: unique to
// the three, as the runner's repeated tag is.
func blockSHA(vol, round, lba string) string {
	s := sha256.Sum256([]byte(vol + "|" + round + "|" + lba + "|"))
	return hex.EncodeToString(s[:])
}

// args are the record args of one call (merged over base).
func (b *blockStore) args(name string, act tr.Action, base map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	p := act.Params
	switch name {
	case "v3_op_write":
		n, _ := strconv.Atoi(p["lbas"])
		out["lba"], out["sha256"], out["round"] = n, blockSHA(p["volume"], p["round"], p["lbas"]), p["round"]
	case "v3_op_snapshot":
		out["name"], out["request"] = p["name"], p["volume"]+"-"+p["name"]
	case "v3_op_restore":
		out["source"], out["snapshot"] = p["volume"], p["snapshot"]
	case "v3_op_release":
		out["target"] = p["target_volume"]
	}
	if p["expect"] != "" {
		out["expect"] = p["expect"]
	}
	return out
}

// apply is a call's effect on the blocks: an unknown write or snapshot is
// taken as having happened (a product may have applied it).
func (b *blockStore) apply(name string, act tr.Action, outcome string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := act.Params
	if outcome != tr.OutcomeOK && (outcome != tr.OutcomeUnknown || (name != "v3_op_write" && name != "v3_op_snapshot")) {
		return
	}
	switch name {
	case "v3_op_create":
		b.data[p["volume"]] = map[string]string{}
	case "v3_op_write":
		if b.data[p["volume"]] == nil {
			b.data[p["volume"]] = map[string]string{}
		}
		b.data[p["volume"]][p["lbas"]] = blockSHA(p["volume"], p["round"], p["lbas"])
	case "v3_op_snapshot":
		b.snaps[p["volume"]+"|"+p["name"]] = maps.Clone(b.data[p["volume"]])
	case "v3_op_restore":
		b.data[p["target_volume"]] = maps.Clone(b.snaps[p["volume"]+"|"+p["snapshot"]])
	case "v3_op_delete":
		delete(b.data, p["volume"])
	}
}

// record is one call's records with its answer out: a read is one
// invoke/complete per lba, each ok one with the sha256 the volume holds.
func (b *blockStore) record(actx *tr.ActionContext, name string, act tr.Action, out string) {
	verb := strings.TrimPrefix(name, "v3_op_")
	vol := act.Params["volume"]
	if name == "v3_op_read" {
		for _, l := range strings.Fields(act.Params["lbas"]) {
			n, _ := strconv.Atoi(l)
			seq, _ := actx.History.Invoke(tr.HistoryRecord{Op: "X." + verb, Verb: verb, Volume: vol, Args: map[string]any{"lba": n}})
			var res map[string]any
			if out == tr.OutcomeOK {
				b.mu.Lock()
				sha, ok := b.data[vol][l]
				b.mu.Unlock()
				if !ok {
					sha = zeroBlock
				}
				res = map[string]any{"sha256": sha}
			}
			_ = actx.History.Complete(seq, out, res)
		}
		return
	}
	if name == "v3_op_restore" {
		vol = act.Params["target_volume"]
	}
	seq, _ := actx.History.Invoke(tr.HistoryRecord{Op: "X." + verb, Verb: verb, Volume: vol, Args: b.args(name, act, nil)})
	b.apply(name, act, out)
	_ = actx.History.Complete(seq, out, nil)
}

// nightAct is the M2 fault run of scenarios/v3block/m2-faults.yaml (its
// defaults: 300 operations, 16 blocks, 32 names, the kill rate, the four
// holders, the master outage rate, the in-operation faults) at one seed.
func nightAct(seed uint64) tr.Action {
	a := inOpAct(strconv.FormatUint(seed, 10))
	a.Params["blocks"] = "16"
	a.Params["pool"] = strings.Join(pool(32), " ")
	a.Params["fault_restart_within"] = "20"
	a.Params["fault_master_outage"] = "0.02"
	return a
}

// c3Verdict is C3 as the checker (checkers/history_check.py) judges a
// history file.
type c3Verdict struct {
	Verdict  string   `json:"verdict"`
	Judged   int      `json:"judged"`
	Findings []string `json:"findings"`
	Exempt   int      `json:"exempt_directions"`
}

func judgeC3(t *testing.T, history string) c3Verdict {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checker cannot judge the fake run")
		}
	}
	out := filepath.Join(filepath.Dir(history), "checks.json")
	end, err := checkerEnd(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", "C3")
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", b)
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("checker: %v\n%s", err, b)
		}
	}
	b, err = os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]c3Verdict
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	return all["C3"]
}

// nightRun is one fake fault run over blocks a correct product keeps; it
// returns the history file.
func nightRun(t *testing.T, seed uint64) string {
	t.Helper()
	f := &faultFake{opDelay: fakeOpDelay}
	f.content, f.pool = newBlockStore(), pool(32)
	f.install(t)
	actx, p := genRunCtx(t)
	if _, err := v3GenRun(context.Background(), actx, nightAct(seed)); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	return p
}

// forcedOnly is the history with every read that the model did not force
// removed (the reads of drawn steps and of the end-of-run sweep): what C3
// judges on it is exercised BY CONSTRUCTION, not by the luck of a draw.
// Writes stay (a later write can only mask a direction, never exercise one).
func forcedOnly(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	drop := map[float64]bool{}
	forced := true // records outside any step (fault events) are kept
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		switch {
		case r["verb"] == "gen_step":
			res, _ := r["result"].(map[string]any)
			forced = res["forced"] != nil
		case r["verb"] == "gen_sweep":
			forced = false
		case r["kind"] == "invoke" && r["verb"] == "read" && !forced:
			drop[r["seq"].(float64)] = true
			continue
		case r["kind"] == "complete" && drop[r["of"].(float64)]:
			continue
		}
		out = append(out, line)
	}
	// Sequence numbers stay consecutive (the checker reads them so): each
	// record and each completion's link are renumbered.
	renum := map[float64]float64{}
	for i, line := range out {
		var r map[string]any
		_ = json.Unmarshal([]byte(line), &r)
		renum[r["seq"].(float64)] = float64(i + 1)
		r["seq"] = i + 1
		if of, ok := r["of"].(float64); ok {
			r["of"] = renum[of]
		}
		b, _ := json.Marshal(r)
		out[i] = string(b)
	}
	p := filepath.Join(t.TempDir(), "forced-history.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// unexercised is C3's "not exercised" findings.
func unexercised(v c3Verdict) []string {
	var out []string
	for _, f := range v.Findings {
		if strings.Contains(f, "not exercised") {
			out = append(out, f)
		}
	}
	return out
}

// nightSeeds are the five runs of the night of 2026-11-27 as m1-nightly
// derives them.
var nightSeeds = randomrun.NightlySeeds(20261127, 5)

// c3ExtraSeeds are night-run seeds kept beside the nightly ones for a pair
// they once lost: on seed 8 the delete of a snapshot a restore target
// depends on (answered unknown, as declared) was drawn on a pending pair's
// source between its two directions and took the source out of the run,
// before that negative was withheld until the pair is settled.
var c3ExtraSeeds = []uint64{8}

// Every restore pair of a fake M2 night run is exercised in both
// directions, and C3 judges, on every nightly seed and every extra seed: in
// the whole history, and BY CONSTRUCTION (only the reads the model forced
// kept). Red: the pair policy before (oldPairs) leaves a pair unexercised
// by construction on at least one of the same seeds.
func TestEveryRestorePairIsExercisedByConstruction(t *testing.T) {
	for _, seed := range append(slices.Clone(nightSeeds), c3ExtraSeeds...) {
		p := nightRun(t, seed)
		full, forced := judgeC3(t, p), judgeC3(t, forcedOnly(t, p))
		t.Logf("seed %d: C3 %s judged %d exempt %d; forced reads only: %s judged %d exempt %d %v", seed, full.Verdict, full.Judged, full.Exempt, forced.Verdict, forced.Judged, forced.Exempt, forced.Findings)
		failed := full.Verdict != "PASS" || full.Judged == 0 || len(unexercised(forced)) != 0 || forced.Judged == 0
		if full.Verdict != "PASS" || full.Judged == 0 {
			t.Errorf("seed %d: C3 %s judged %d: %v", seed, full.Verdict, full.Judged, full.Findings)
		}
		if bad := unexercised(forced); len(bad) != 0 || forced.Judged == 0 {
			t.Errorf("seed %d: by construction: judged %d, %v", seed, forced.Judged, bad)
		}
		cov := runCoverage(t, p)
		t.Logf("seed %d: notes %v", seed, cov["notes"])
		keepFailed(t, failed, seed, p)
		if bad := modelAgreesWithC3(cov, full, restoresC3(t, p)); len(bad) != 0 {
			t.Errorf("seed %d: the generator's C3 is not the checker's: %v", seed, bad)
		}
		t.Logf("seed %d: pair_hold %v", seed, cov["pair_hold"])
	}
	// Red: the old pair policy on the nightly seed where it leaves pairs
	// unexercised by construction (two of the five do; this one run keeps
	// the control and the test under its budget).
	oldPairs = true
	defer func() { oldPairs = false }()
	seed := nightSeeds[2]
	p := nightRun(t, seed)
	full, forced := judgeC3(t, p), judgeC3(t, forcedOnly(t, p))
	t.Logf("old policy, seed %d: C3 %s judged %d; forced reads only: %s judged %d %v", seed, full.Verdict, full.Judged, forced.Verdict, forced.Judged, unexercised(forced))
	if len(unexercised(forced)) == 0 {
		t.Fatalf("red control: the old pair policy exercised every pair by construction on seed %d", seed)
	}
}

// A run with forced C3 steps replays exactly: the replay re-executes the
// same steps, the pair windows and their retries among them, with the same
// outcomes.
func TestGenReplayOfARunWithForcedC3StepsMatches(t *testing.T) {
	f := &faultFake{opDelay: fakeOpDelay}
	f.content, f.pool = newBlockStore(), pool(32)
	f.install(t)
	actx, a := genRunCtx(t)
	if _, err := v3GenRun(context.Background(), actx, nightAct(nightSeeds[0])); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	pairSteps := 0
	for _, st := range stepsOf(t, a) {
		pairSteps += btoi(st["forced"] == "pair")
	}
	if pairSteps == 0 {
		t.Fatal("no forced pair step in the run")
	}
	f.content = newBlockStore()
	out, b, err := replayInto(t, a)
	// A direct replay judges nothing (no runner_src): its match is _unjudged.
	if err != nil || out["value"] != "match_unjudged" {
		t.Fatalf("replay: %v %v %v", out, err, lastVerb(t, b, "gen_replay").Result)
	}
	sa, sb := stepsOf(t, a), stepsOf(t, b)
	if len(sa) != len(sb) {
		t.Fatalf("%d steps recorded, %d replayed", len(sa), len(sb))
	}
	for n, st := range sa {
		if st["forced"] == "pair" && (sb[n]["action"] != st["action"] || sb[n]["forced"] != "pair" || !reflectEqual(sb[n]["params"], st["params"])) {
			t.Fatalf("step %d: recorded %v, replayed %v", n, st, sb[n])
		}
	}
}

func reflectEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// pairReady drives a generator to a restore pair g1|g2 whose target has
// served and read its inherited lbas: the source -> target window is due.
func pairReady(t *testing.T, faulty bool) *Generator {
	t.Helper()
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(4), Blocks: 8})
	g.m.faulty = faulty
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"), op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"))
	drive(g, d0(g)) // the target's first attach
	drive(g, d0(g)) // its inherited lbas
	return g
}

// A direction whose forced write answered unknown (a fault cut it) is not
// exercised, as C3 judges it: the model forces it again with a new round;
// one whose read was not answered ok is forced again too. After pairTries
// windows it is given up and noted.
func TestAPairDirectionNotExercisedIsForcedAgain(t *testing.T) {
	g := pairReady(t, true)
	w := d0(g)
	if w.Forced != "pair" || w.Action != "v3_op_write" || w.Volume != "g1" || w.Params["round"] != "p-g1-g2-1" {
		t.Fatalf("first window step %+v", w)
	}
	g.Learn(w, tr.OutcomeUnknown)
	r := d0(g)
	if r.Action != "v3_op_read" || r.Volume != "g2" || r.Params["lbas"] != "2" {
		t.Fatalf("second window step %+v", r)
	}
	g.Learn(r, tr.OutcomeOK)
	if g.m.c3["g1|g2"].ex[0] {
		t.Fatal("an unknown write exercised the direction")
	}
	w2 := d0(g)
	if w2.Action != "v3_op_write" || w2.Volume != "g1" || w2.Params["lbas"] != "2" || w2.Params["round"] != "p-g1-g2-1b" {
		t.Fatalf("the retry %+v", w2)
	}
	g.Learn(w2, tr.OutcomeOK)
	r2 := d0(g)
	g.Learn(r2, tr.OutcomeUnknown) // the read did not answer ok
	w3 := d0(g)
	if w3.Params["round"] != "p-g1-g2-1c" {
		t.Fatalf("the second retry %+v", w3)
	}
	g.Learn(w3, tr.OutcomeOK)
	g.Learn(d0(g), tr.OutcomeOK)
	if !g.m.c3["g1|g2"].ex[0] {
		t.Fatal("an ok write read back ok did not exercise the direction")
	}
	if d := g.m.Due(); len(d) > 0 && d[0].Forced == "pair" {
		t.Fatalf("a window after the direction was exercised: %+v", d[0])
	}
	// A masking write: the reader's own write of the block between the two
	// steps leaves the direction not exercised (C3), and it is forced again.
	g2 := pairReady(t, false)
	g2.Learn(d0(g2), tr.OutcomeOK)
	g2.Learn(op("v3_op_write", "g2", "lbas", "2", "round", "m"), tr.OutcomeOK)
	g2.Learn(d0(g2), tr.OutcomeOK)
	if g2.m.c3["g1|g2"].ex[0] {
		t.Fatal("a masked write exercised the direction")
	}
	if d := d0(g2); d.Params["round"] != "p-g1-g2-1b" {
		t.Fatalf("no retry after a masked direction: %+v", d)
	}
	// Given up after pairTries windows, noted.
	g3 := pairReady(t, true)
	for i := 0; i < pairTries; i++ {
		g3.Learn(d0(g3), tr.OutcomeUnknown)
		g3.Learn(d0(g3), tr.OutcomeOK)
	}
	g3.m.Due()
	notes := strings.Join(g3.m.Notes(), "; ")
	if !strings.Contains(notes, "pair not exercised: g1|g2: source -> target after 3 windows") {
		t.Fatalf("notes %q", notes)
	}
}

// A side whose holder was killed, or fenced, is waited for: the pair is not
// dropped, no window step runs on it, and the window runs once it serves.
// A side out of the run (unknown) drops the pair, noted. Red: the old
// policy drops the pair at the kill.
func TestAPairWaitsForAKilledSide(t *testing.T) {
	for _, old := range []bool{false, true} {
		oldPairs = old
		g := pairReady(t, true)
		g.m.vols["g2"].killed = true
		if d := g.m.Due(); len(d) > 0 && d[0].Forced == "pair" && d[0].Volume == "g2" {
			t.Fatalf("a window step on a killed side: %+v", d[0])
		}
		if old {
			if !strings.Contains(strings.Join(g.m.Notes(), ";"), "g1|g2: g2: holder killed") {
				t.Fatalf("red control: the old policy kept the pair: %v", g.m.Notes())
			}
			continue
		}
		if len(g.m.Notes()) != 0 || g.m.vols["g1"].pairDone["g1|g2"] {
			t.Fatalf("the pair was dropped at the kill: %v", g.m.Notes())
		}
		g.m.vols["g2"].killed = false
		g.m.vols["g2"].fenced = true
		if d := g.m.Due(); len(d) > 0 && d[0].Forced == "pair" && d[0].Volume == "g2" {
			t.Fatalf("a window step on a fenced side: %+v", d[0])
		}
		g.m.vols["g2"].fenced = false
		var got []string
		for d := g.m.Due(); len(d) > 0 && d[0].Forced == "pair"; d = g.m.Due() {
			got = append(got, d[0].Action+" "+d[0].Volume)
			g.Learn(d[0], tr.OutcomeOK)
		}
		if strings.Join(got, ",") != "v3_op_write g1,v3_op_read g2" || !g.m.c3["g1|g2"].ex[0] {
			t.Fatalf("the window after the side came back: %v", got)
		}
		g.m.vols["g2"].state = stUnknown
		g.m.Due()
		if !strings.Contains(strings.Join(g.m.Notes(), ";"), "g1|g2: g2: out of the run") {
			t.Fatalf("a side out of the run: %v", g.m.Notes())
		}
	}
	oldPairs = false
}

// The cause on a hardware night (run 3 of the 2026-11-28 rc.3 nights): the
// source -> target window had started (seq 570, the pair write on the
// source) when the store pause's forced target, a snapshot, was proposed on
// the same source (seq 573) and its follow-up stopped it (seq 601), so the
// target -> source read on the source never ran. A pending pair's sides
// stay held while any window step is owed: no in-operation fault target on
// them, and no detach after a store pause. Red: the old policy released
// the hold once the windows were queued.
func TestAPairSideMidWindowIsNoFaultTarget(t *testing.T) {
	for _, old := range []bool{false, true} {
		oldPairs = old
		g := pairReady(t, true)
		for i := 0; i < pairDelay; i++ { // the T -> S window queued (both, under the old policy)
			g.Learn(op("v3_op_read", "g1", "lbas", "6"), tr.OutcomeOK)
		}
		w := d0(g)
		if w.Forced != "pair" || w.Volume != "g1" {
			t.Fatalf("old %v: first window step %+v", old, w)
		}
		g.Learn(w, tr.OutcomeOK) // the source's pair write ran
		tgt, ok := g.m.TargetOp("v3_op_snapshot")
		after := g.m.AfterStorePause(op("v3_op_snapshot", "g1", "name", "g1-s9"))
		stops := slices.ContainsFunc(after, func(o GenOp) bool { return o.Action == "v3_op_stop" })
		if old {
			if !ok || tgt.Volume != "g1" || !stops {
				t.Fatalf("red control: the old policy kept the hold mid-window (target %+v %v, stop %v)", tgt, ok, stops)
			}
			continue
		}
		if ok || stops {
			t.Fatalf("a side mid-window: fault target %+v %v, follow-ups %+v", tgt, ok, after)
		}
	}
	oldPairs = false
}

// runCoverage is a fake run's gen-coverage.json (beside its history).
func runCoverage(t *testing.T, history string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(history), "gen-coverage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cov map[string]any
	if err := json.Unmarshal(b, &cov); err != nil {
		t.Fatal(err)
	}
	return cov
}

// c3Restore is one ok restore of a history: the pair C3 judges.
type c3Restore struct {
	src, tgt string
	seq      uint64 // the restore's completion
}

// restoresC3 are a history's ok restores, as C3 reads them
// (checkers/history_check.py restores: the invoke's volume is the target,
// args.source the source).
func restoresC3(t *testing.T, history string) []c3Restore {
	t.Helper()
	var out []c3Restore
	inv := map[uint64]tr.HistoryRecord{}
	for _, r := range records(t, history) {
		switch {
		case r.Kind == tr.HistoryInvoke:
			inv[r.Seq] = r
		case r.Kind == tr.HistoryComplete && r.Outcome == tr.OutcomeOK && inv[r.Of].Verb == "restore":
			src, _ := inv[r.Of].Args["source"].(string)
			out = append(out, c3Restore{src, inv[r.Of].Volume, r.Seq})
		}
	}
	return out
}

// modelAgreesWithC3: C3 is the definition. The generator's claims
// (coverage pairs_c3) must be exactly the history's ok restores, each bound
// to one restore (names are never reused, so a source|target pair names
// one restore, and its seq is reported), and each direction's claim must
// be C3's verdict on it: C3 judges every restore pair in both directions
// and reports each direction it did not see exercised ("<x> -> <y> not
// exercised"), so a claimed direction is exercised exactly when C3 has no
// such finding for it (a direction the generator does not claim is not
// checked: the sweep's reads, which the model does not learn, may exercise
// it). C3 must have judged (not UNKNOWN). Each disagreement is returned.
func modelAgreesWithC3(cov map[string]any, v c3Verdict, restores []c3Restore) []string {
	var bad []string
	if v.Verdict == "UNKNOWN" {
		return []string{"C3 did not judge: " + strings.Join(v.Findings, "; ")}
	}
	real := map[string]c3Restore{}
	for _, r := range restores {
		if _, twice := real[r.src+"|"+r.tgt]; twice {
			bad = append(bad, "two restores of "+r.src+"|"+r.tgt)
		}
		real[r.src+"|"+r.tgt] = r
	}
	claimed := map[string]bool{}
	pairs, _ := cov["pairs_c3"].([]any)
	for _, x := range pairs {
		p, _ := x.(map[string]any)
		key, _ := p["pair"].(string)
		r, ok := real[key]
		switch {
		case !ok:
			bad = append(bad, "a claim with no restore in the history: "+key)
			continue
		case claimed[key]:
			bad = append(bad, "claimed twice: "+key)
		}
		claimed[key] = true
		for _, d := range []struct {
			key, finding string
		}{
			{"source_to_target", r.src + " -> " + r.tgt + " not exercised: no write to the source"},
			{"target_to_source", r.tgt + " -> " + r.src + " not exercised: no write to the target"},
		} {
			denied := slices.ContainsFunc(v.Findings, func(f string) bool { return strings.HasPrefix(f, d.finding) })
			// A direction the generator does not claim may still be one C3
			// saw exercised (the end-of-run sweep's reads are not learnt).
			if claim, _ := p[d.key].(bool); claim && denied {
				bad = append(bad, fmt.Sprintf("generator exercised, C3 not: %s (restore seq %d)", d.finding, r.seq))
			}
		}
	}
	for _, r := range restores {
		if !claimed[r.src+"|"+r.tgt] {
			bad = append(bad, fmt.Sprintf("a restore the generator does not claim: %s|%s (seq %d)", r.src, r.tgt, r.seq))
		}
	}
	return bad
}

// The definition check itself: a claim C3 denies, an invented pair, a missing claim,
// an empty claim list with restores in the history, and a C3 that did not
// judge are each caught; the exact claims pass.
func TestModelAgreesWithC3CatchesEveryMismatch(t *testing.T) {
	restores := []c3Restore{{"g1", "g2", 9}}
	claim := func(pairs ...map[string]any) map[string]any {
		out := []any{}
		for _, p := range pairs {
			out = append(out, p)
		}
		return map[string]any{"pairs_c3": out}
	}
	both := map[string]any{"pair": "g1|g2", "source_to_target": true, "target_to_source": true}
	pass := c3Verdict{Verdict: "PASS", Judged: 4}
	if bad := modelAgreesWithC3(claim(both), pass, restores); len(bad) != 0 {
		t.Fatalf("the exact claims: %v", bad)
	}
	denyST := c3Verdict{Verdict: "FAIL", Judged: 2, Findings: []string{"g1 -> g2 not exercised: no write to the source read back on the target at the same block"}}
	for name, c := range map[string]struct {
		cov      map[string]any
		v        c3Verdict
		restores []c3Restore
	}{
		"a claim C3 denies":                        {claim(both), denyST, restores},
		"an invented pair":                         {claim(both, map[string]any{"pair": "g7|g8", "source_to_target": true, "target_to_source": true}), pass, restores},
		"an invented pair, no restore at all":      {claim(map[string]any{"pair": "g7|g8", "source_to_target": true, "target_to_source": true}), pass, nil},
		"a missing claim":                          {claim(both), pass, append(slices.Clone(restores), c3Restore{"g3", "g4", 20})},
		"no pairs_c3, a restore in the history":    {map[string]any{}, pass, restores},
		"empty pairs_c3, a restore in the history": {claim(), pass, restores},
		"C3 did not judge":                         {claim(both), c3Verdict{Verdict: "UNKNOWN", Findings: []string{"operations overlap"}}, restores},
	} {
		if bad := modelAgreesWithC3(c.cov, c.v, c.restores); len(bad) == 0 {
			t.Errorf("%s: passed", name)
		}
	}
	// C3 UNKNOWN on shared content returns before the later pairs: their
	// "not exercised" findings are absent without being judged, so it can
	// never pass the agreement.
	shared := c3Verdict{Verdict: "UNKNOWN", Judged: 1, Findings: []string{"g1 and g2 were written the same content at lba 3: the directions cannot be told apart"}}
	if bad := modelAgreesWithC3(claim(both), shared, restores); len(bad) == 0 {
		t.Fatal("a C3 UNKNOWN on shared content passed the agreement")
	}
	// The denial is matched to its direction only.
	other := c3Verdict{Verdict: "FAIL", Findings: []string{"g2 -> g1 not exercised: no write to the target read back on the source at the same block"}}
	if bad := modelAgreesWithC3(claim(map[string]any{"pair": "g1|g2", "source_to_target": true, "target_to_source": false}), other, restores); len(bad) != 0 {
		t.Fatalf("a matching claim: %v", bad)
	}
}

// checkerMargin is the time kept before the test's deadline to cancel,
// kill and join a checker (and its WaitDelay), so the checker never
// outlives the test and Go's timeout panic never comes first.
const checkerMargin = 30 * time.Second

// checkerWaitDelay is how long a killed checker's output pipes are waited
// for after the kill.
const checkerWaitDelay = 5 * time.Second

// checkerEnd is when a checker started now must be done: 5 minutes, or the
// test's deadline less checkerMargin when that is sooner. With less than
// the margin left it refuses: the checker is not started.
func checkerEnd(t *testing.T) (time.Time, error) {
	d, ok := t.Deadline()
	return checkerEndAt(time.Now(), d, ok)
}

// checkerEndAt is checkerEnd at now, for a test deadline d (ok: it has one).
func checkerEndAt(now, d time.Time, ok bool) (time.Time, error) {
	end := now.Add(5 * time.Minute)
	if ok {
		if d.Add(-checkerMargin).Before(end) {
			end = d.Add(-checkerMargin)
		}
		if !end.After(now) {
			return end, fmt.Errorf("checker not started: less than %v left before the test's deadline", checkerMargin)
		}
	}
	return end, nil
}

// runBounded runs a command until end: at end its context kills it, and
// the call returns only after the process was waited for (WaitDelay bounds
// its pipes). A command killed at end answers context.DeadlineExceeded.
func runBounded(end time.Time, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = checkerWaitDelay
	b, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return b, ctx.Err()
	}
	return b, err
}

// The bound holds against a checker that hangs: a child that sleeps far
// past a short bound is killed and joined, and the call returns well
// before the time a harness would wait.
func TestABoundedCheckerThatHangsEndsCleanly(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python")
		}
	}
	start := time.Now()
	_, err = runBounded(start.Add(time.Second), py, "-I", "-c", "import time; time.sleep(120)")
	took := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a hanging child: %v", err)
	}
	if took > time.Second+checkerWaitDelay+5*time.Second {
		t.Fatalf("the hanging child was joined after %v", took)
	}
	// Too little time left: the checker is refused before it starts; with
	// time, it ends checkerMargin before the deadline.
	now := time.Now()
	if _, err := checkerEndAt(now, now.Add(checkerMargin-time.Second), true); err == nil {
		t.Fatal("a checker started with less than the margin left")
	}
	if end, err := checkerEndAt(now, now.Add(time.Minute), true); err != nil || !end.Equal(now.Add(time.Minute-checkerMargin)) {
		t.Fatalf("end %v, %v", end, err)
	}
}

// One enumeration of the negatives counts one withheld draw, whatever the
// number of candidates the hold withheld in it: two held volumes at the
// snapshot cap are 2 candidates, and the source's dependent snapshot delete
// (declared answered unknown, held while its pair is pending) a third, in 1
// draw.
func TestTheHoldCountsOneDrawPerEnumeration(t *testing.T) {
	g := pairReady(t, false) // g1|g2 pending, both serving
	for _, n := range []string{"g1", "g2"} {
		v := g.m.vols[n]
		for len(v.snaps) < MaxSnapshots {
			v.snaps = append(v.snaps, fmt.Sprintf("%s-x%d", n, len(v.snaps)))
		}
	}
	before := g.m.hold
	g.m.Negatives()
	if d, w := g.m.hold.draws-before.draws, g.m.hold.withheld-before.withheld; d != 1 || w != 2+len(g.m.vols["g1"].targets) {
		t.Fatalf("one enumeration counted %d draws and %d candidates, want 1 and %d", d, w, 2+len(g.m.vols["g1"].targets))
	}
}

// The dependency-kill cell is a cell of every run that can kill a holder,
// by an ordinary kill or an in-operation one: with ordinary kills off and
// in-operation kills on it is reached when counted, and never reached when
// not; a run with no holder kill at all has no such cell.
func TestTheDependencyKillCellFollowsHolderKills(t *testing.T) {
	cell := func(cfg GenConfig, kills int) (reached, missed bool) {
		g, err := NewGenerator(cfg)
		if err != nil {
			t.Fatal(err)
		}
		g.m.hold.depKillsOut = kills
		cov := g.Coverage()
		fc, _ := cov["fault_cells"].(map[string]int)
		never, _ := cov["cells_never_reached"].([]string)
		return fc[CellDepKill] > 0, slices.Contains(never, CellDepKill)
	}
	inOp := GenConfig{Seed: 1, Ops: 50, Pool: pool(4), Blocks: 8, MasterOutage: 0.05, FaultProcesses: []string{"blockvolume:0"},
		InOp: randomrun.InOpFaults{During: []string{"v3_op_write"}}}
	if r, m := cell(inOp, 1); !r || m {
		t.Fatalf("in-operation kills only, one dependency kill: reached %v, missed %v", r, m)
	}
	if r, m := cell(inOp, 0); r || !m {
		t.Fatalf("in-operation kills only, none: reached %v, missed %v", r, m)
	}
	none := inOp
	none.InOp = randomrun.InOpFaults{}
	if r, m := cell(none, 0); r || m {
		t.Fatalf("no holder kill at all: reached %v, missed %v", r, m)
	}
}

// modelCells runs n seeds through the model (the product answer() gives)
// and returns, per coverage cell, the seeds that reached it, the completed
// restores per seed, and the C3 exemptions requested (set-aside pairs).
func modelCells(t *testing.T, n int, kills bool) (cells map[string]int, restores []int, aside, withheld int) {
	t.Helper()
	cells = map[string]int{}
	for seed := uint64(1); seed <= uint64(n); seed++ {
		cfg := GenConfig{Seed: seed, Ops: 300, Pool: pool(32), Blocks: 16}
		ops, g := []GenOp(nil), (*Generator)(nil)
		if kills {
			ops, g = runKills(t, cfg)
		} else {
			ops, g = run(t, cfg)
		}
		for c, k := range g.Coverage()["cells"].(map[string]int) {
			if k > 0 {
				cells[c]++
			}
		}
		done := 0
		for _, o := range ops {
			done += btoi(o.Action == "v3_op_restore" && o.Negative == "" && answer(o) == "ok")
		}
		restores = append(restores, done)
		for _, c := range g.m.c3 {
			aside += btoi(c.aside)
		}
		withheld += g.m.hold.probeRestores
	}
	return cells, restores, aside, withheld
}

// The gate on what the pair hold costs: 300 seeds x 300 ops through the
// model, with the hold and without it (noHold). Every cell reached in at
// least 10% of the seeds without the hold is reached with it in at least
// half as many seeds; the completed restores with the hold total at least
// 80% of those without; and the seeds with at least two completed restores
// (the release probe's precondition) number at least 80% of those without.
// No cell is named as excluded: naming one needs a ruling.
//
// It runs twice: on the model's product alone, and with the holder kills of
// scenarios/v3block/m2-faults.yaml (rate 0.05, four holders, restart within
// 20 operations) applied by runKills, so the costs that arise only while a
// side is down (a window or a probe waiting) are in the comparison too. The
// in-operation faults, the store pause and the master outages need an
// operation's real timing: the five-seed fake run is their only evidence.
func TestThePairHoldCostIsBoundedModelLevel(t *testing.T) {
	const seeds = 300
	for _, kills := range []bool{false, true} {
		t.Run(map[bool]string{false: "no faults", true: "holder kills"}[kills], func(t *testing.T) { holdCostGate(t, seeds, kills) })
	}
}

// holdCostGate is the gate's comparison, on the model's product (answer())
// or with the m2-faults holder kills applied (runKills).
func holdCostGate(t *testing.T, seeds int, kills bool) {
	with, rWith, aside, withheld := modelCells(t, seeds, kills)
	noHold = true
	without, rWithout, _, _ := modelCells(t, seeds, kills)
	noHold = false
	t.Logf("restore candidates withheld from a probe-pending source (Ordinary): %d", withheld)
	sum := func(xs []int) (total, two int) {
		for _, x := range xs {
			total += x
			two += btoi(x >= 2)
		}
		return total, two
	}
	tw, twoW := sum(rWith)
	to, twoO := sum(rWithout)
	t.Logf("restores completed: with the hold %d, without %d; seeds with two or more: with %d, without %d; set-aside pairs %d", tw, to, twoW, twoO, aside)
	t.Logf("restores per seed, with: %v", rWith)
	t.Logf("restores per seed, without: %v", rWithout)
	for _, c := range []string{"v3_op_release|stopped", "v3_op_release|reserved", "v3_op_release|serving"} {
		t.Logf("%s: with the hold %d seeds, without %d", c, with[c], without[c])
	}
	for _, c := range slices.Sorted(maps.Keys(without)) {
		if without[c]*10 < seeds {
			continue
		}
		if with[c]*2 < without[c] {
			t.Errorf("cell %s: reached in %d seeds with the hold, %d without", c, with[c], without[c])
		}
	}
	if tw*5 < to*4 {
		t.Errorf("restores completed with the hold %d, below 80%% of %d without", tw, to)
	}
	if twoW*5 < twoO*4 {
		t.Errorf("seeds with two or more restores with the hold %d, below 80%% of %d without", twoW, twoO)
	}
}

// The release probe sets one pair aside only in a run with two or more
// pairs, and only one: a one-pair run keeps its pair for C3 (no probe);
// with two pairs the probe window replaces the set-aside pair's target ->
// source: the readback, the stop and the release negative, after its
// source -> target ran.
func TestTheReleaseProbeSetsOnePairAsideOnlyWithTwoPairs(t *testing.T) {
	g := pairReady(t, false) // one pair, g1|g2
	for i := 0; i < pairDelay+1; i++ {
		for d := g.m.Due(); len(d) > 0 && (d[0].Forced == "pair" || d[0].Forced == "probe"); d = g.m.Due() {
			g.Learn(d[0], answer(d[0]))
		}
		g.Learn(op("v3_op_read", "g1", "lbas", "6"), tr.OutcomeOK)
	}
	if g.m.c3["g1|g2"].aside || g.m.asideChosen {
		t.Fatal("a one-pair run set its only pair aside")
	}
	// Two pairs: a second restore of another source before the first's
	// target -> source is due.
	g2, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(6), Blocks: 8})
	drive(g2, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"), op("v3_op_create", "g3"), op("v3_op_attach", "g3", "host", "0"),
		op("v3_op_write", "g3", "lbas", "1", "round", "r"), op("v3_op_snapshot", "g3", "name", "g3-s1"),
		op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"), op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g4"))
	var steps []string
	for i := 0; i < 40; i++ {
		d := g2.m.Due()
		if len(d) == 0 {
			g2.Learn(op("v3_op_read", "g1", "lbas", "2"), tr.OutcomeOK)
			continue
		}
		if d[0].Forced == "probe" {
			steps = append(steps, d[0].Action+" "+d[0].Volume+" "+d[0].Negative)
		}
		g2.Learn(d[0], answer(d[0]))
	}
	aside := 0
	for _, c := range g2.m.c3 {
		aside += btoi(c.aside)
	}
	if aside != 1 || len(steps) == 0 {
		t.Fatalf("two pairs: %d set aside, probe steps %v", aside, steps)
	}
	last := steps[len(steps)-1]
	if !strings.HasPrefix(last, "v3_op_release ") || !slices.ContainsFunc(steps, func(s string) bool { return strings.HasPrefix(s, "v3_op_stop ") }) {
		t.Fatalf("the probe window %v", steps)
	}
	for k, c := range g2.m.c3 {
		if c.aside && (!c.ex[0] || !c.probed || c.ex[1]) {
			t.Fatalf("%s: set aside with source -> target %v, probed %v, target -> source %v", k, c.ex[0], c.probed, c.ex[1])
		}
	}
}

// reachedCells is the union of the coverage cells a run reached: its
// ordinary cells and fault cells counted above zero.
func reachedCells(cov map[string]any, into map[string]bool) {
	for _, k := range []string{"cells", "fault_cells"} {
		m, _ := cov[k].(map[string]any)
		for c, n := range m {
			if f, _ := n.(float64); f > 0 {
				into[c] = true
			}
		}
	}
}

// restoresOf counts a history's restore steps: proposed (ordinary, not a
// negative) and completed ok.
func restoresOf(t *testing.T, history string) (proposed, ok int) {
	t.Helper()
	recs := records(t, history)
	inv := map[uint64]tr.HistoryRecord{}
	for _, r := range recs {
		switch {
		case r.Verb == "gen_step" && r.Result["action"] == "v3_op_restore" && r.Result["negative"] == nil:
			proposed++
		case r.Kind == tr.HistoryInvoke:
			inv[r.Seq] = r
		case r.Kind == tr.HistoryComplete && r.Outcome == tr.OutcomeOK && inv[r.Of].Verb == "restore" && inv[r.Of].Args["expect"] == nil:
			ok++
		}
	}
	return proposed, ok
}

// A log, not a gate (the gate is TestThePairHoldCostIsBoundedModelLevel):
// the five nightly seeds' fake runs with the hold and without it (noHold),
// their unions of coverage cells side by side, and each run's restores and
// pairs. Five seeds cannot tell a rare cell's luck from a loss, and the ten
// runs take about 30 minutes, so it runs only when C3_HOLD_LOG is set:
//
//	C3_HOLD_LOG=1 go test -p 1 ./packs/v3block -run TestFiveSeedHoldComparisonLog -v -timeout 90m
func TestFiveSeedHoldComparisonLog(t *testing.T) {
	if os.Getenv("C3_HOLD_LOG") == "" {
		t.Skip("a log only: set C3_HOLD_LOG=1 (about 30 minutes; give it -timeout 90m)")
	}
	union := map[bool]map[string]bool{true: {}, false: {}}
	for _, hold := range []bool{true, false} {
		noHold = !hold
		for _, seed := range nightSeeds {
			p := nightRun(t, seed)
			cov := runCoverage(t, p)
			reachedCells(cov, union[hold])
			proposed, ok := restoresOf(t, p)
			v := judgeC3(t, p)
			ph, _ := cov["pair_hold"].(map[string]any)
			t.Logf("hold %v, seed %d: restores proposed %d, ok %d; pairs %v; C3 %s judged %d", hold, seed, proposed, ok, ph["pairs"], v.Verdict, v.Judged)
		}
	}
	noHold = false
	var lost, gained []string
	for c := range union[false] {
		if !union[true][c] {
			lost = append(lost, c)
		}
	}
	for c := range union[true] {
		if !union[false][c] {
			gained = append(gained, c)
		}
	}
	slices.Sort(lost)
	slices.Sort(gained)
	for _, hold := range []bool{true, false} {
		t.Logf("union, hold %v: %v", hold, slices.Sorted(maps.Keys(union[hold])))
	}
	t.Logf("union with the hold: %d cells; without: %d; reached only without: %v; only with: %v", len(union[true]), len(union[false]), lost, gained)

}

// One fake night run at the seed C3_SEED names (a soak's seed, say): C3
// passes and judges, in the whole history and by construction (only the
// reads the model forced kept). A run takes minutes, so it runs only when
// C3_SEED is set:
//
//	C3_SEED=20261216 go test -p 1 ./packs/v3block -run TestNightRunAtASeed -v -timeout 30m
func TestNightRunAtASeed(t *testing.T) {
	env := os.Getenv("C3_SEED")
	if env == "" {
		t.Skip("one seed's night run: set C3_SEED (a few minutes)")
	}
	seed, err := strconv.ParseUint(env, 10, 64)
	if err != nil {
		t.Fatalf("C3_SEED %q: %v", env, err)
	}
	p := nightRun(t, seed)
	full, forced := judgeC3(t, p), judgeC3(t, forcedOnly(t, p))
	cov := runCoverage(t, p)
	proposed, ok := restoresOf(t, p)
	ph, _ := cov["pair_hold"].(map[string]any)
	t.Logf("seed %d: restores proposed %d, ok %d; pairs %v; dependent snapshot deletes %v", seed, proposed, ok, ph["pairs"], snapDelDependentAnswers(t, p))
	t.Logf("seed %d: C3 %s judged %d exempt %d; forced reads only: %s judged %d exempt %d %v", seed, full.Verdict, full.Judged, full.Exempt, forced.Verdict, forced.Judged, forced.Exempt, forced.Findings)
	failed := full.Verdict != "PASS" || full.Judged == 0 || forced.Verdict != "PASS" || forced.Judged == 0
	keepFailed(t, failed, seed, p)
	if full.Verdict != "PASS" || full.Judged == 0 {
		t.Errorf("seed %d: C3 %s judged %d: %v", seed, full.Verdict, full.Judged, full.Findings)
	}
	if forced.Verdict != "PASS" || forced.Judged == 0 {
		t.Errorf("seed %d: by construction: C3 %s judged %d: %v", seed, forced.Verdict, forced.Judged, forced.Findings)
	}
}

// snapDelDependentAnswers counts a history's negative snapshot deletes (the
// delete of a snapshot a restore target depends on) by their answer.
func snapDelDependentAnswers(t *testing.T, history string) map[string]int {
	t.Helper()
	out := map[string]int{}
	neg := false
	for _, r := range records(t, history) {
		switch {
		case r.Verb == "gen_step":
			neg = r.Result["action"] == "v3_op_snapshot_delete" && r.Result["negative"] == limDeleteSnapDep
		case neg && r.Kind == tr.HistoryComplete:
			out[r.Outcome]++
			neg = false
		}
	}
	return out
}

// keepFailed copies a failing run's history and coverage into the
// directory C3_KEEP_DIR names, when it is set, so the cause is read from
// the history's records, not from the code (a test's temp dir is removed).
func keepFailed(t *testing.T, failed bool, seed uint64, history string) {
	t.Helper()
	dir := os.Getenv("C3_KEEP_DIR")
	if !failed || dir == "" {
		return
	}
	for _, name := range []string{"history.jsonl", "gen-coverage.json"} {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(history), name))
		if err != nil {
			t.Logf("keep %s: %v", name, err)
			continue
		}
		out := filepath.Join(dir, fmt.Sprintf("seed-%d-%s", seed, name))
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Logf("keep %s: %v", out, err)
			continue
		}
		t.Logf("kept %s", out)
	}
}

// A release probe given up before its source's stop releases the pair from
// the probe: its ordinary target -> source window runs, so C3 still judges
// it. Given up after the stop, the direction stays owed and is noted.
func TestAProbeGivenUpBeforeItsStopFallsBackToTheWindow(t *testing.T) {
	setup := func() (*Generator, *pairWin) {
		g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(6), Blocks: 8})
		drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
			op("v3_op_snapshot", "g1", "name", "g1-s1"), op("v3_op_create", "g3"), op("v3_op_attach", "g3", "host", "0"),
			op("v3_op_write", "g3", "lbas", "1", "round", "r"), op("v3_op_snapshot", "g3", "name", "g3-s1"),
			op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"), op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g4"))
		for i := 0; i < 40; i++ {
			for _, w := range g.m.wins {
				if w.probe {
					return g, w
				}
			}
			if d := g.m.Due(); len(d) > 0 {
				g.Learn(d[0], answer(d[0]))
			} else {
				g.Learn(op("v3_op_read", "g1", "lbas", "2"), tr.OutcomeOK)
			}
		}
		t.Fatal("no probe window")
		return nil, nil
	}
	g, w := setup()
	c := g.m.c3[w.key]
	g.m.probeDropped(w)
	g.m.wins = slices.DeleteFunc(g.m.wins, func(x *pairWin) bool { return x == w })
	c.open[1] = false
	if c.aside {
		t.Fatal("a probe given up before its stop kept the pair set aside")
	}
	// The window comes as for any pair: pairDelay drawn operations after
	// both sides serve.
	for i := 0; i <= pairDelay && !slices.ContainsFunc(g.m.wins, func(x *pairWin) bool { return x.key == w.key && x.dir == 1 && !x.probe }); i++ {
		g.Learn(op("v3_op_read", "g3", "lbas", "1"), tr.OutcomeOK)
		g.m.Due()
	}
	if !slices.ContainsFunc(g.m.wins, func(x *pairWin) bool { return x.key == w.key && x.dir == 1 && !x.probe }) {
		t.Fatalf("no target -> source window after the probe was given up: %v", g.m.Notes())
	}
	// The window runs: its steps are due in order, answered ok, and the
	// model then judges target -> source exercised, as C3 does (its write
	// on the target, read back on the source), and settles the pair.
	// (The other pair's window steps are due too; only this pair's count.)
	src, tgt, _ := strings.Cut(w.key, "|")
	var ran []string
	for d := g.m.Due(); len(d) > 0 && (d[0].Forced == "pair" || d[0].Forced == "probe"); d = g.m.Due() {
		if d[0].Volume == src || d[0].Volume == tgt {
			ran = append(ran, d[0].Action+" "+d[0].Volume)
		}
		g.Learn(d[0], tr.OutcomeOK)
	}
	if len(ran) < 2 || ran[0] != "v3_op_write "+tgt || ran[1] != "v3_op_read "+src {
		t.Fatalf("the fall-back window ran %v", ran)
	}
	if !c.ex[1] || c.aside || slices.ContainsFunc(ran, func(s string) bool {
		return strings.HasPrefix(s, "v3_op_stop") || strings.HasPrefix(s, "v3_op_release")
	}) {
		t.Fatalf("after the fall-back window: target -> source %v, aside %v, steps %v", c.ex[1], c.aside, ran)
	}
	if !g.m.vols[src].pairDone[w.key] {
		t.Fatalf("the pair was not settled after its window: %v", g.m.Notes())
	}
	g, w = setup()
	w.ops = slices.DeleteFunc(w.ops, func(o GenOp) bool { return o.Action != "v3_op_release" }) // the stop has run
	g.m.probeDropped(w)
	if !g.m.c3[w.key].aside || !strings.Contains(strings.Join(g.m.Notes(), ";"), "release probe dropped after its stop: "+w.key) {
		t.Fatalf("after its stop: %v", g.m.Notes())
	}
}

// runKills is run (the model and answer()) with the holder kills of
// m2-faults.yaml applied as the runner applies them: the schedule's kill
// after its operation resolved to a holder that serves (KillTarget), the
// holder down (FaultRan) until its restart, then a healthy record that
// shows it serving again. A kill that finds no holder is skipped with its
// restart. The in-operation faults and master outages are not applied.
func runKills(t *testing.T, cfg GenConfig) ([]GenOp, *Generator) {
	t.Helper()
	cfg.Faults, cfg.FaultProcesses, cfg.RestartWithin = 0.05, []string{"blockvolume:0", "blockvolume:1", "blockvolume:2", "blockvolume:3"}, 20
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events := g.Schedule().Events
	resolved := map[string]string{} // scheduled process -> the holder its kill took down
	var ops []GenOp
	for {
		o, ok := g.Next()
		if !ok {
			break
		}
		ops = append(ops, o)
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		for _, e := range events {
			if e.AfterOp != o.No {
				continue
			}
			switch e.Action {
			case FaultKill:
				target, ok := g.m.KillTarget(e.Process)
				if !ok {
					continue
				}
				resolved[e.Process] = target
				g.m.FaultRan(FaultKill, target, tr.OutcomeOK)
				g.Fault(FaultKill, target)
			case FaultRestart:
				target := resolved[e.Process]
				if target == "" {
					continue
				}
				delete(resolved, e.Process)
				g.m.FaultRan(FaultRestart, target, tr.OutcomeOK)
				g.Fault(FaultRestart, target)
				g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Verb: VerbHealthyRecord, Result: map[string]any{"healthy": true, "not_serving": []any{}}})
			}
		}
	}
	return ops, g
}

// A write that lands on the release probe's source between the window's
// read-back and its stop (a master outage's write: a fault event runs
// between two steps, and the model's windows, unlike the generator's queue,
// outlive it) is read back before the stop: every block written before the
// stop is read after its last write, so C1 never reports it written and
// never read afterwards (the soak's v09 lba 6, an outage write after the
// probe's reads). Red control: the outage write itself, without it the stop
// follows the planned reads with nothing read again.
func TestAWriteBetweenTheProbeReadBackAndItsStopIsReadBack(t *testing.T) {
	for _, outage := range []bool{true, false} {
		g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(6), Blocks: 8})
		drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
			op("v3_op_snapshot", "g1", "name", "g1-s1"), op("v3_op_create", "g3"), op("v3_op_attach", "g3", "host", "0"),
			op("v3_op_write", "g3", "lbas", "1", "round", "r"), op("v3_op_snapshot", "g3", "name", "g3-s1"),
			op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"), op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g4"))
		var w *pairWin
		for i := 0; i < 40 && w == nil; i++ {
			for _, x := range g.m.wins {
				if x.probe {
					w = x
				}
			}
			if w != nil {
				break
			}
			if d := g.m.Due(); len(d) > 0 {
				g.Learn(d[0], answer(d[0]))
			} else {
				g.Learn(op("v3_op_read", "g1", "lbas", "2"), tr.OutcomeOK)
			}
		}
		if w == nil {
			t.Fatal("no probe window")
		}
		src, _, _ := strings.Cut(w.key, "|")
		// The probe's read-back runs up to its stop.
		var ran []string
		for d := g.m.Due(); len(d) > 0; d = g.m.Due() {
			if d[0].Volume == src && d[0].Action == "v3_op_stop" {
				break
			}
			if d[0].Volume == src {
				ran = append(ran, d[0].Action+" "+d[0].Params["lbas"])
			}
			g.Learn(d[0], answer(d[0]))
		}
		if len(g.m.vols[src].dirty) != 0 {
			t.Fatalf("%s: dirty %v after the probe's read-back %v", src, sortedLBAs(g.m.vols[src].dirty), ran)
		}
		// A master outage after the last read: one write on every serving
		// volume, learnt as the fault run learns it.
		lba := -1
		if outage {
			for _, o := range g.m.OutageWrites(14) {
				if o.Volume == src {
					lba, _ = strconv.Atoi(o.Params["lbas"])
				}
				g.Learn(o, tr.OutcomeOK)
			}
			if lba < 0 {
				t.Fatalf("the outage wrote nothing on the probe's source %s", src)
			}
		}
		// Up to the stop: the outage's block is read on the source first.
		var after []string
		stopped := false
		for d := g.m.Due(); len(d) > 0; d = g.m.Due() {
			if d[0].Volume == src {
				after = append(after, d[0].Action+" "+d[0].Params["lbas"])
			}
			g.Learn(d[0], answer(d[0]))
			if d[0].Volume == src && d[0].Action == "v3_op_stop" {
				stopped = true
				break
			}
		}
		if !stopped {
			t.Fatalf("outage %v: the probe never stopped %s: %v", outage, src, after)
		}
		if outage {
			want := []string{"v3_op_read " + strconv.Itoa(lba), "v3_op_stop "}
			if strings.Join(after, "|") != strings.Join(want, "|") {
				t.Fatalf("after the outage write of %s lba %d the probe ran %q, want %q (a block written before the stop, never read after)", src, lba, after, want)
			}
		} else if strings.Join(after, "|") != "v3_op_stop " {
			t.Fatalf("no write after the read-back: the probe ran %q, want only its stop", after)
		}
	}
}

// The negative "delete a snapshot that has a restore target" is declared
// answered unknown (outcomes.json: snapshot_has_dependents on the store
// path, layout_refused on the holder's), and an unknown answer takes its
// volume out of the run (Learn). Drawn on a side of a pending restore pair
// it ends the pair's C3 directions: in a 24 h soak it was drawn on the
// release probe's source after the probe's stop and before its release, the
// source left the run, the release was never issued and target -> source
// stayed owed (C3 coverage FAIL). It is withheld from the probe's source
// until the probe has run, and proposed again after. Red control: before the
// hold, the stopped probe source is offered it.
func TestADependentSnapshotDeleteIsWithheldFromTheProbeSource(t *testing.T) {
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(6), Blocks: 8})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"), op("v3_op_create", "g3"), op("v3_op_attach", "g3", "host", "0"),
		op("v3_op_write", "g3", "lbas", "1", "round", "r"), op("v3_op_snapshot", "g3", "name", "g3-s1"),
		op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"), op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g4"))
	dependent := func(vol string) bool {
		return slices.ContainsFunc(g.m.Negatives(), func(o GenOp) bool { return o.Volume == vol && o.Negative == limDeleteSnapDep })
	}
	// Run until the probe's stop has run on its source.
	var src string
	for i := 0; i < 80 && src == ""; i++ {
		d := g.m.Due()
		if len(d) == 0 {
			g.Learn(op("v3_op_read", "g1", "lbas", "2"), tr.OutcomeOK)
			continue
		}
		g.Learn(d[0], answer(d[0]))
		if d[0].Forced == "probe" && d[0].Action == "v3_op_stop" {
			src = d[0].Volume
		}
	}
	if src == "" {
		t.Fatal("the probe's stop never ran")
	}
	if !g.m.held(g.m.vols[src]) {
		t.Fatalf("the probe source %s is not held after its stop", src)
	}
	if dependent(src) {
		t.Fatalf("the stopped probe source %s is offered the dependent snapshot delete (answered unknown, it ends the probe)", src)
	}
	// Once the pair is settled the negative is proposed again: its coverage
	// is kept.
	for k := range g.m.vols[src].targets {
		g.m.vols[src].pairDone[pairKey(g.m.vols[src], g.m.vols[g.m.vols[src].targets[k]])] = true
	}
	for _, c := range g.m.c3 {
		if c.src == src {
			c.aside, c.probed = false, true
		}
	}
	if !dependent(src) {
		t.Fatalf("after its pair settled, %s is not offered the dependent snapshot delete", src)
	}
}

// An ordinary pending pair (not the probe's) loses its source the same way:
// the dependent snapshot delete, answered unknown as declared, drawn on the
// source after source -> target and before target -> source takes the source
// out of the run. It is withheld until both directions are exercised (the
// pair settled). Red control (from review): one pair, no probe, the negative
// still offered in the window.
func TestAnOrdinaryPendingPairKeepsItsSource(t *testing.T) {
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 50, Pool: pool(6), Blocks: 8})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"),
		op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"),
		op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"))
	for i := 0; i < 20; i++ {
		c := g.m.c3["g1|g2"]
		src := g.m.vols["g1"]
		if c != nil && c.ex[0] && !c.ex[1] && g.m.held(src) && !g.m.probeSource(src) {
			if slices.ContainsFunc(g.m.Negatives(), func(o GenOp) bool { return o.Volume == "g1" && o.Negative == limDeleteSnapDep }) {
				t.Fatal("the dependent snapshot delete is offered on an ordinary pair's source before target -> source")
			}
			return
		}
		due := g.m.Due()
		if len(due) == 0 {
			break
		}
		g.Learn(due[0], answer(due[0]))
	}
	t.Fatal("did not reach the window between the pair's two directions")
}
