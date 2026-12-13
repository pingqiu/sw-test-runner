package v3block

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// fwSHA is the fake's pattern of a write round: what a read-back of its lba
// shows once it is placed.
func fwSHA(round string) string {
	s := sha256.Sum256([]byte(round))
	return hex.EncodeToString(s[:])
}

// fwFake stands in for the load's typed operations (write, cut) and for the
// typed read and observe a resolution issues. Each records its invoke and
// complete (or observe) as the declared actions do. The nth call of the
// verb given by unknownAt answers unknown; with window set, that call first
// opens a store pause (the typed fault_apply, answered ok) and a restore of
// it (the typed fault_restore, answered ok) is recorded window later. The
// read answers read (by lba: "new" the pattern of the last write invoked on
// it, "old" the one before it, anything else that text as its sha256).
type fwFake struct {
	unknownVerb string
	unknownAt   int
	window      time.Duration // 0: no store pause
	read        string
	faultKey    string // the pause's fault_key ("": fwFaultKey)
	faultVols   string // the volumes its apply names ("": none)
	noLSN       bool   // an ok write records no typed LSN
	lsnValue    any    // an ok write's lsn_after as this value (nil: 10 * n)

	mu       sync.Mutex
	calls    map[string]int
	patterns map[string][]string // lba -> the patterns of the writes invoked on it, in order
	restored chan struct{}
}

const fwFaultKey = "store_pause:weed-volume"

func (f *fwFake) pause(h *tr.History) error {
	key := f.faultKey
	if key == "" {
		key = fwFaultKey
	}
	args := map[string]any{"fault_key": key, "process": "weed-volume", "bound_seconds": 75}
	if f.faultVols != "" {
		args["volumes"] = f.faultVols
	}
	seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.StorePause", Verb: "fault_apply", Args: args})
	if err != nil {
		return err
	}
	if err := h.Complete(seq, tr.OutcomeOK, map[string]any{}); err != nil {
		return err
	}
	go func() {
		defer close(f.restored)
		time.Sleep(f.window)
		seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.StoreContinue", Verb: "fault_restore",
			Args: map[string]any{"fault_key": key, "process": "weed-volume"}})
		if err == nil {
			_ = h.Complete(seq, tr.OutcomeOK, map[string]any{})
		}
	}()
	return nil
}

func (f *fwFake) handler(name string) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		h := actx.History
		vol := act.Params["volume"]
		var verb, op string
		args := map[string]any{}
		res := map[string]any{}
		switch name {
		case "v3_op_write":
			verb, op = "write", "HolderInterface.Write"
			lba, err := strconv.Atoi(act.Params["lbas"])
			if err != nil {
				return nil, fmt.Errorf("fake write: lbas %q", act.Params["lbas"])
			}
			round := act.Params["round"]
			args["lba"], args["round"], args["sha256"] = lba, round, fwSHA(round)
			f.mu.Lock()
			f.patterns[act.Params["lbas"]] = append(f.patterns[act.Params["lbas"]], fwSHA(round))
			f.mu.Unlock()
		case "v3_op_cut":
			verb, op = "cut", "HolderInterface.Commit"
		case "v3_op_read":
			verb, op = "read", "Guest.Read"
			lba, err := strconv.Atoi(act.Params["lbas"])
			if err != nil {
				return nil, fmt.Errorf("fake read: lbas %q", act.Params["lbas"])
			}
			args["lba"] = lba
			f.mu.Lock()
			ps := f.patterns[act.Params["lbas"]]
			switch {
			case f.read == "new" && len(ps) > 0:
				res["sha256"] = ps[len(ps)-1]
			case f.read == "old" && len(ps) > 1:
				res["sha256"] = ps[len(ps)-2]
			default:
				res["sha256"] = f.read
			}
			f.mu.Unlock()
		case "v3_op_observe":
			err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "observe", Volume: vol, Result: map[string]any{
				"head": map[string]any{"gen": 7, "epoch": 1, "holder": "s1/r1", "state": "attached"}, "snapshots": []any{},
				"head_diag": map[string]any{"position": 9, "current": map[string]any{"Hash": []any{1, 2}}}}})
			return map[string]string{"value": "observed"}, err
		default:
			return nil, fmt.Errorf("fake: the load called %s", name)
		}
		f.mu.Lock()
		f.calls[verb]++
		n := f.calls[verb]
		f.mu.Unlock()
		seq, err := h.Invoke(tr.HistoryRecord{Client: "c1", Op: op, Verb: verb, Volume: vol, Args: args})
		if err != nil {
			return nil, err
		}
		outcome := tr.OutcomeOK
		if verb == f.unknownVerb && n == f.unknownAt {
			if f.window > 0 {
				if err := f.pause(h); err != nil {
					return nil, err
				}
			}
			time.Sleep(20 * time.Millisecond)
			outcome = tr.OutcomeUnknown
			res["detail"] = "timeout after 150ms"
		} else {
			time.Sleep(time.Millisecond)
			if verb == "write" && !f.noLSN {
				res["lsn_after"] = 10 * n // the durable LSN read after an ok write
				if f.lsnValue != nil {
					res["lsn_after"] = f.lsnValue
				}
			}
		}
		if err := h.Complete(seq, outcome, res); err != nil {
			return nil, err
		}
		return map[string]string{"value": outcome}, nil
	}
}

// fwRun runs the load as the soak does (open loop, max_inflight 1, one
// volume, settled_as) over f, and closes the history once the load and
// any restore are done.
func fwRun(t *testing.T, f *fwFake, over map[string]string) (*tr.ActionContext, string) {
	t.Helper()
	f.calls, f.patterns, f.restored = map[string]int{}, map[string][]string{}, make(chan struct{})
	if f.window == 0 {
		close(f.restored)
	}
	actx, p := deadlineCtx(t, &fakeNode{})
	actx.Vars["run_tag"] = "t1"
	old := churnHandler
	churnHandler = f.handler
	t.Cleanup(func() { churnHandler = old })
	params := map[string]string{"volumes": "v1", "lbas": "0", "cut_every": "100000", "duration": "4s", "rate": "20",
		"max_inflight": "1", "settled_as": "ld_settled"}
	for k, v := range over {
		params[k] = v
	}
	if _, err := capRun(t, actx, capParams(params)); err != nil {
		t.Fatalf("the load answered a runner error: %v", err)
	}
	select {
	case <-f.restored:
	case <-time.After(10 * time.Second):
		t.Fatal("the restore never ran")
	}
	_ = actx.History.Close()
	return actx, p
}

// fwMarks are the records a window test judges, by index in the history.
type fwMarks struct {
	rs                    []tr.HistoryRecord
	opened, restored      int // the fault_apply's and the fault_restore's ok completes (-1: none)
	unknown, unknownInv   int // the load operation's unknown complete and its invoke (-1: none)
	resolve               int // the load's load_resolve record (-1: none)
	loadOps               []int
	faultSheds, resolveNo int
}

func fwMark(t *testing.T, p string) fwMarks {
	t.Helper()
	m := fwMarks{rs: historyRecords(t, p), opened: -1, restored: -1, unknown: -1, unknownInv: -1, resolve: -1}
	inv := map[uint64]int{}
	for i, r := range m.rs {
		switch {
		case r.Kind == tr.HistoryInvoke:
			inv[r.Seq] = i
			if r.Volume == "v1" && (r.Verb == "write" || r.Verb == "cut") {
				m.loadOps = append(m.loadOps, i)
			}
		case r.Kind == tr.HistoryComplete:
			j, ok := inv[r.Of]
			if !ok {
				continue
			}
			v := m.rs[j]
			switch {
			case v.Verb == "fault_apply" && r.Outcome == tr.OutcomeOK:
				m.opened = i
			case v.Verb == "fault_restore" && r.Outcome == tr.OutcomeOK:
				m.restored = i
			case (v.Verb == "write" || v.Verb == "cut") && r.Outcome == tr.OutcomeUnknown && m.unknown < 0:
				m.unknown, m.unknownInv = i, j
			}
		case r.Kind == tr.HistoryObserve && r.Verb == "load_shed":
			if r.Result["reason"] == "fault_window" {
				m.faultSheds++
			}
		case r.Kind == tr.HistoryObserve && r.Verb == "load_resolve":
			if m.resolve < 0 {
				m.resolve = i
			}
			m.resolveNo++
		}
	}
	return m
}

func fwOneSummary(t *testing.T, p string) map[string]any {
	t.Helper()
	s := capSummaries(t, p)
	if len(s) != 1 {
		t.Fatalf("%d capacity load_summary records, want 1", len(s))
	}
	return s[0]
}

// A load operation answering unknown inside a declared store-pause window
// does not stop the load: it admits nothing while the window is open (each
// slot a typed shed, reason fault_window), resolves the unknown operation
// after the restore's ok completion by a typed observation (a write: the
// read-back of its lba, placed by the old or the new pattern; a cut: the
// volume's HEAD observed), records the resolution, and only then resumes.
func TestCapacityLoadUnknownInAStorePauseIsResolvedAfterItThenResumes(t *testing.T) {
	cases := []struct {
		name, verb, read, placed, by string
		over                         map[string]string
	}{
		{"write placed new", "write", "new", "new", "read", nil},
		{"write placed old", "write", "old", "old", "read", nil},
		{"cut", "cut", "new", "observed", "observe", map[string]string{"cut_first": "true"}},
		{"cut after writes", "cut", "new", "observed", "observe", map[string]string{"cut_every": "2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := 3
			if tc.verb == "cut" {
				at = 1
			}
			f := &fwFake{unknownVerb: tc.verb, unknownAt: at, window: 400 * time.Millisecond, read: tc.read}
			actx, p := fwRun(t, f, tc.over)
			m := fwMark(t, p)
			if m.opened < 0 || m.restored < 0 || m.unknown < 0 {
				t.Fatalf("no window or no unknown answer in the history (opened %d restored %d unknown %d)", m.opened, m.restored, m.unknown)
			}
			if m.resolve < 0 {
				t.Fatalf("no load_resolve record: the unknown %s (seq %d) inside the window was never resolved", tc.verb, m.rs[m.unknownInv].Seq)
			}
			for _, i := range m.loadOps {
				r := m.rs[i]
				if i > m.opened && i < m.restored {
					t.Errorf("seq %d (%s) was invoked while the store pause was open (seqs %d..%d)", r.Seq, r.Verb, m.rs[m.opened].Seq, m.rs[m.restored].Seq)
				}
				if i > m.unknown && i < m.resolve {
					t.Errorf("seq %d (%s) was invoked between the unknown answer (seq %d) and its resolution (seq %d)", r.Seq, r.Verb, m.rs[m.unknown].Seq, m.rs[m.resolve].Seq)
				}
			}
			if m.faultSheds == 0 {
				t.Errorf("no slot shed with reason fault_window while the window was open")
			}
			if m.resolve < m.restored {
				t.Fatalf("the resolution (seq %d, %v) comes before the restore's completion (seq %d)", m.rs[m.resolve].Seq, m.rs[m.resolve].Result, m.rs[m.restored].Seq)
			}
			z := m.rs[m.resolve].Result
			if z["resolved"] != true || z["placed"] != tc.placed || z["of"] != float64(m.rs[m.unknownInv].Seq) || z["fault_key"] != fwFaultKey {
				t.Errorf("load_resolve %v: want resolved, placed %s, of seq %d, fault_key %s", z, tc.placed, m.rs[m.unknownInv].Seq, fwFaultKey)
			}
			if tc.verb == "cut" {
				// The cut's record carries the HEAD read and the load's last
				// acknowledged write LSN before the cut's invoke (the ok write's
				// lsn_after), so a checker can place the cut.
				var lsn, of any
				writes := map[uint64]tr.HistoryRecord{}
				for _, r := range m.rs[:m.unknownInv] {
					if r.Kind == tr.HistoryInvoke && r.Verb == "write" && r.Volume == "v1" {
						writes[r.Seq] = r
					}
					if w, ok := writes[r.Of]; ok && r.Kind == tr.HistoryComplete && r.Outcome == tr.OutcomeOK {
						lsn, of = r.Result["lsn_after"], float64(w.Seq)
					}
				}
				for _, k := range []string{"head_gen", "position", "write_lsn", "write_lsn_of"} {
					if _, ok := z[k]; !ok {
						t.Errorf("load_resolve of the cut has no %s: %v", k, z)
					}
				}
				if z["write_lsn"] != lsn || z["write_lsn_of"] != of {
					t.Errorf("load_resolve write_lsn %v (of %v), want %v (of %v): the last ok write before the cut", z["write_lsn"], z["write_lsn_of"], lsn, of)
				}
				if tc.name == "cut after writes" && lsn == nil {
					t.Errorf("no ok write before the cut: the case tests nothing")
				}
			}
			// The typed observation it rests on lies between the restore and it.
			byVerb := map[string]string{"read": "read", "observe": "observe"}[tc.by]
			found := false
			for _, r := range m.rs[m.restored:m.resolve] {
				if r.Volume == "v1" && r.Verb == byVerb && float64(r.Seq) == z["by"] {
					found = true
				}
			}
			if !found {
				t.Errorf("load_resolve by %v: no %s of v1 between the restore and the resolution", z["by"], byVerb)
			}
			later := 0
			for _, i := range m.loadOps {
				if i > m.resolve {
					later++
				}
			}
			if later == 0 {
				t.Errorf("no load operation after the resolution: the load did not resume")
			}
			if got := actx.Vars["ld_settled"]; got != "settled" {
				t.Errorf("settled_as var %q after every unknown was resolved, want settled", got)
			}
			s := fwOneSummary(t, p)
			if s["stopped"] != nil || s["unknowns_resolved"] != float64(1) || s["windows_waited"] != float64(1) {
				t.Errorf("load_summary stopped %v, unknowns_resolved %v, windows_waited %v: want null, 1, 1", s["stopped"], s["unknowns_resolved"], s["windows_waited"])
			}
			if n, _ := s["shed_fault_window"].(float64); int(n) != m.faultSheds {
				t.Errorf("load_summary shed_fault_window %v, %d load_shed records", s["shed_fault_window"], m.faultSheds)
			}
		})
	}
}

// The control: an unknown answer outside any declared window still stops
// the load, as before, and nothing resolves it.
func TestCapacityLoadUnknownOutsideAWindowStillStops(t *testing.T) {
	f := &fwFake{unknownVerb: "write", unknownAt: 3, read: "new"}
	actx, p := fwRun(t, f, nil)
	m := fwMark(t, p)
	if m.unknown < 0 {
		t.Fatal("no unknown answer")
	}
	for _, i := range m.loadOps {
		if i > m.unknown {
			t.Errorf("seq %d (%s) was invoked after an unknown answer outside any window", m.rs[i].Seq, m.rs[i].Verb)
		}
	}
	if m.resolveNo != 0 || m.faultSheds != 0 {
		t.Errorf("%d load_resolve and %d fault_window shed records with no window", m.resolveNo, m.faultSheds)
	}
	if got := actx.Vars["ld_settled"]; got != "unresolved" {
		t.Errorf("settled_as var %q, want unresolved", got)
	}
	st, _ := fwOneSummary(t, p)["stopped"].(map[string]any)
	if st["by"] != "unknown" || st["action"] != "v3_op_write" {
		t.Errorf("load_summary stopped %v: want the unknown write named", st)
	}
}

// The control: a read-back that shows neither the old nor the new pattern
// is recorded as such (placed neither, not resolved, why named); the load
// does not resume and says unresolved. The checkers judge the read.
func TestCapacityLoadReadBackShowingNeitherPatternStopsTheLoad(t *testing.T) {
	f := &fwFake{unknownVerb: "write", unknownAt: 3, window: 300 * time.Millisecond, read: "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}
	actx, p := fwRun(t, f, nil)
	m := fwMark(t, p)
	if m.resolve < 0 {
		t.Fatal("no load_resolve record for the read-back")
	}
	z := m.rs[m.resolve].Result
	if z["resolved"] != false || z["placed"] != "neither" || z["why"] == nil || z["why"] == "" {
		t.Errorf("load_resolve %v: want resolved false, placed neither, why named", z)
	}
	for _, i := range m.loadOps {
		if i > m.unknown {
			t.Errorf("seq %d (%s) was invoked after an unresolved unknown", m.rs[i].Seq, m.rs[i].Verb)
		}
	}
	if got := actx.Vars["ld_settled"]; got != "unresolved" {
		t.Errorf("settled_as var %q, want unresolved", got)
	}
	st, _ := fwOneSummary(t, p)["stopped"].(map[string]any)
	if st["by"] != "unknown" || st["resolution"] == nil {
		t.Errorf("load_summary stopped %v: want the unknown write named with its failed resolution", st)
	}
}

// fwChecks swaps the pack's product checks for a copy whose unknown_windows
// rows are rows, for the test's length.
func fwChecks(t *testing.T, rows []map[string]any) {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal(checksJSON, &c); err != nil {
		t.Fatal(err)
	}
	c["unknown_windows"] = rows
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	old := checksJSON
	checksJSON = b
	t.Cleanup(func() { checksJSON = old })
}

func fwRow(prefix, scope string) map[string]any {
	return map[string]any{"fault_key_prefix": prefix, "subjects_arg": "volumes", "scope": scope, "cite": "a test row"}
}

// The load's declared windows are the product checks' unknown_windows rows
// (the checkers' declared_windows), not a list of its own: a fault whose
// key a row's prefix starts holds and resolves; one no row declares is no
// window, and its unknown stops the load.
func TestCapacityLoadWindowsAreTheChecksUnknownWindowsRows(t *testing.T) {
	var c struct {
		Rows []struct {
			Prefix string `json:"fault_key_prefix"`
		} `json:"unknown_windows"`
	}
	if err := json.Unmarshal(checksJSON, &c); err != nil || len(c.Rows) == 0 {
		t.Fatalf("the product checks declare no unknown_windows rows (%v)", err)
	}
	resolved := func(t *testing.T, f *fwFake) bool {
		t.Helper()
		_, p := fwRun(t, f, nil)
		m := fwMark(t, p)
		if m.unknown < 0 {
			t.Fatal("no unknown answer")
		}
		return m.resolve >= 0 && m.rs[m.resolve].Result["resolved"] == true
	}
	for _, r := range c.Rows {
		t.Run("product row "+r.Prefix, func(t *testing.T) {
			if !resolved(t, &fwFake{unknownVerb: "write", unknownAt: 3, window: 300 * time.Millisecond, read: "new", faultKey: r.Prefix + "x"}) {
				t.Errorf("a fault keyed %sx (a product row's prefix) held no window", r.Prefix)
			}
		})
	}
	t.Run("a row added in a copy", func(t *testing.T) {
		fwChecks(t, []map[string]any{fwRow("disk_pause:", "shared_backend")})
		if !resolved(t, &fwFake{unknownVerb: "write", unknownAt: 3, window: 300 * time.Millisecond, read: "new", faultKey: "disk_pause:d1"}) {
			t.Errorf("a fault keyed by the copy's row held no window")
		}
	})
	t.Run("a prefix no row declares", func(t *testing.T) {
		fwChecks(t, []map[string]any{fwRow("disk_pause:", "shared_backend")})
		if resolved(t, &fwFake{unknownVerb: "write", unknownAt: 3, window: 300 * time.Millisecond, read: "new"}) {
			t.Errorf("a store pause held a window though the checks declare no store_pause row")
		}
	})
}

// A per_volume row opens a window only for the volumes its apply names (the
// row's subjects_arg), as the checkers read it; a shared_backend row naming
// none covers every volume.
func TestCapacityLoadPerVolumeWindowCoversOnlyItsVolumes(t *testing.T) {
	cases := []struct {
		name, scope, vols string
		want              bool
	}{
		{"per_volume naming the load volume", "per_volume", "v1", true},
		{"per_volume naming another volume", "per_volume", "tgt", false},
		{"per_volume naming none", "per_volume", "", false},
		{"shared_backend naming none", "shared_backend", "", true},
		{"shared_backend naming another volume", "shared_backend", "tgt", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fwChecks(t, []map[string]any{fwRow("store_pause:", tc.scope)})
			_, p := fwRun(t, &fwFake{unknownVerb: "write", unknownAt: 3, window: 300 * time.Millisecond, read: "new", faultVols: tc.vols}, nil)
			m := fwMark(t, p)
			got := m.resolve >= 0 && m.rs[m.resolve].Result["resolved"] == true
			if got != tc.want {
				t.Errorf("resolved %v, want %v (resolve records %d, fault_window sheds %d)", got, tc.want, m.resolveNo, m.faultSheds)
			}
			if !tc.want && (m.faultSheds != 0 || m.resolveNo != 0) {
				t.Errorf("a window the row does not open for v1 held the load (%d sheds, %d resolve records)", m.faultSheds, m.resolveNo)
			}
		})
	}
}

// fwHistory writes recs (each: kind, verb, args, of, outcome) as a history
// file, seqs from 1 in order, and returns its path.
func fwHistory(t *testing.T, recs []tr.HistoryRecord) string {
	t.Helper()
	var b []byte
	for i, r := range recs {
		r.Seq, r.MonoNs = uint64(i+1), int64(i+1)*1e6
		if r.Client == "" {
			r.Client = "runner"
		}
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b = append(append(b, line...), '\n')
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func fwFault(verb, key string) tr.HistoryRecord {
	op := map[string]string{"fault_apply": "Env.StorePause", "fault_restore": "Env.StoreContinue"}[verb]
	return tr.HistoryRecord{Kind: tr.HistoryInvoke, Op: op, Verb: verb, Args: map[string]any{"fault_key": key}}
}

func fwDone(of uint64, outcome string) tr.HistoryRecord {
	return tr.HistoryRecord{Kind: tr.HistoryComplete, Of: of, Outcome: outcome}
}

// A second apply of a key whose window is open leaves that window open for
// good (the checkers' declared_windows: no restore closes it), whatever the
// second apply answers: the load keeps holding past the restore that
// follows, as C0 still calls the window open. The generator should never
// double-apply; the run's judge FAILs the window as never closed.
func TestLoadWindowDoubleApplyKeepsTheWindowOpen(t *testing.T) {
	rows := []loadWindowRow{{prefix: "store_pause:", subjectsArg: "volumes", scope: "shared_backend"}}
	for _, second := range []string{tr.OutcomeOK, tr.OutcomeRefused} {
		t.Run("second apply "+second, func(t *testing.T) {
			p := fwHistory(t, []tr.HistoryRecord{
				fwFault("fault_apply", "store_pause:s"), fwDone(1, tr.OutcomeOK), // the window, proven at 2
				fwFault("fault_apply", "store_pause:s"), fwDone(3, second), // applied again while open
				fwFault("fault_restore", "store_pause:s"), fwDone(5, tr.OutcomeOK),
			})
			v, err := newLoadWindowView(p, []string{"v1"}, 0, rows)
			if err != nil {
				t.Fatal(err)
			}
			w, err := v.open()
			if err != nil {
				t.Fatal(err)
			}
			if w == nil || w.applySeq != 1 {
				t.Errorf("open window %+v after the restore, want the first apply's (seq 1) still open", w)
			}
		})
	}
}

// The golden windows: one synthetic history judged by both the load's
// window reader and the checkers' declared_windows
// (checkers/testdata/declared-windows; the Python side is
// checkers/test_declared_windows_golden.py). The two must yield the same
// windows with the same open or closed verdicts.
func TestLoadWindowsMatchTheGoldenDeclaredWindows(t *testing.T) {
	dir := filepath.Join("..", "..", "checkers", "testdata", "declared-windows")
	rb, err := os.ReadFile(filepath.Join(dir, "rows.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := readLoadWindowRows(rb)
	if err != nil {
		t.Fatal(err)
	}
	var universe struct {
		Volumes []string `json:"volumes"`
	}
	if err := json.Unmarshal(rb, &universe); err != nil {
		t.Fatal(err)
	}
	eb, err := os.ReadFile(filepath.Join(dir, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	type win struct {
		Key      string   `json:"key"`
		ApplySeq uint64   `json:"apply_seq"`
		ProofSeq uint64   `json:"proof_seq"`
		EndSeq   *uint64  `json:"end_seq"`
		Closed   bool     `json:"closed"`
		Covers   []string `json:"covers"`
	}
	var exp struct {
		Windows []win `json:"windows"`
	}
	if err := json.Unmarshal(eb, &exp); err != nil {
		t.Fatal(err)
	}
	v, err := newLoadWindowView(filepath.Join(dir, "history.jsonl"), universe.Volumes, 0, rows)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := v.all()
	if err != nil {
		t.Fatal(err)
	}
	var got []win
	for _, w := range ws {
		g := win{Key: w.key, ApplySeq: w.applySeq, ProofSeq: w.openSeq, Closed: w.closeSeq != 0, Covers: []string{}}
		if w.closeSeq != 0 {
			e := w.closeSeq
			g.EndSeq = &e
		}
		for _, vol := range universe.Volumes {
			if w.covers(vol) {
				g.Covers = append(g.Covers, vol)
			}
		}
		got = append(got, g)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(exp.Windows)
	if string(gb) != string(wb) {
		t.Errorf("the load's windows differ from the golden ones:\n got  %s\n want %s", gb, wb)
	}
}

// Two restores of one key, both invoked after the apply's proof, complete
// out of order: the window ends at the FIRST-INVOKED restore's ok
// completion (as C0's declared_windows takes it), so the load does not
// resume on the later-invoked one's earlier completion; a first-invoked
// restore answered other than ok closes nothing, and the next restore's ok
// completion ends the window.
func TestLoadWindowEndsAtTheFirstInvokedRestore(t *testing.T) {
	rows := []loadWindowRow{{prefix: "store_pause:", subjectsArg: "volumes", scope: "shared_backend"}}
	head := []tr.HistoryRecord{
		fwFault("fault_apply", "store_pause:s"), fwDone(1, tr.OutcomeOK), // proven at 2
		fwFault("fault_restore", "store_pause:s"), fwFault("fault_restore", "store_pause:s"), // 3, 4
		fwDone(4, tr.OutcomeOK), // 5: the later-invoked restore answers first
	}
	open := func(t *testing.T, recs []tr.HistoryRecord) *loadWindow {
		t.Helper()
		v, err := newLoadWindowView(fwHistory(t, recs), []string{"v1"}, 0, rows)
		if err != nil {
			t.Fatal(err)
		}
		w, err := v.open()
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if w := open(t, head); w == nil {
		t.Errorf("the window closed on the later-invoked restore's completion (seq 5) while the first-invoked one (seq 3) is unanswered")
	}
	for _, tc := range []struct {
		first string
		end   uint64
	}{{tr.OutcomeOK, 6}, {tr.OutcomeRefused, 5}} {
		recs := append(append([]tr.HistoryRecord{}, head...), fwDone(3, tc.first))
		v, err := newLoadWindowView(fwHistory(t, recs), []string{"v1"}, 0, rows)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := v.all()
		if err != nil {
			t.Fatal(err)
		}
		if len(ws) != 1 || ws[0].closeSeq != tc.end {
			t.Errorf("first-invoked restore %s: windows %+v, want one ending at seq %d", tc.first, ws, tc.end)
		}
	}
}

// The load's last acknowledged write before a cut with no typed LSN is not
// LSN 0: the cut's load_resolve marks the frontier unproven
// (write_lsn_unproven true, write_lsn null, write_lsn_of the write), apart
// from no acknowledged write at all (write_lsn and write_lsn_of null, not
// marked unproven).
func TestCapacityLoadCutResolutionMarksAnUnreadWriteLSNUnproven(t *testing.T) {
	for _, tc := range []struct {
		name     string
		noLSN    bool
		lsn      any
		over     map[string]string
		unproven bool
	}{
		{"writes without an LSN", true, nil, map[string]string{"cut_every": "2"}, true},
		{"an LSN written 20.0", false, json.Number("20.0"), map[string]string{"cut_every": "2"}, true},
		{"a negative LSN", false, json.Number("-1"), map[string]string{"cut_every": "2"}, true},
		{"a fractional LSN", false, json.Number("20.5"), map[string]string{"cut_every": "2"}, true},
		{"an LSN as a string", false, "20", map[string]string{"cut_every": "2"}, true},
		{"an LSN as a bool", false, true, map[string]string{"cut_every": "2"}, true},
		{"writes with an LSN", false, nil, map[string]string{"cut_every": "2"}, false},
		{"no write before the cut", false, nil, map[string]string{"cut_first": "true"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fwFake{unknownVerb: "cut", unknownAt: 1, window: 300 * time.Millisecond, read: "new", noLSN: tc.noLSN, lsnValue: tc.lsn}
			_, p := fwRun(t, f, tc.over)
			m := fwMark(t, p)
			if m.resolve < 0 {
				t.Fatal("no load_resolve record")
			}
			z := m.rs[m.resolve].Result
			got, _ := z["write_lsn_unproven"].(bool)
			if got != tc.unproven {
				t.Errorf("load_resolve write_lsn_unproven %v, want %v: %v", z["write_lsn_unproven"], tc.unproven, z)
			}
			if tc.unproven && (z["write_lsn"] != nil || z["write_lsn_of"] == nil) {
				t.Errorf("an unread write LSN recorded as write_lsn %v (of %v): want null, of the write", z["write_lsn"], z["write_lsn_of"])
			}
		})
	}
}
