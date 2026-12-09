package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// Every function that decides an outcome, one row per cell.
func TestParseV3ctl(t *testing.T) {
	id := strings.Repeat("ab", 16)
	for _, c := range []struct {
		name, out string
		code      int
		want      string
	}{
		{"ok", `{"outcome":"ok","volume":"v001","layout_id":"` + id + `","call_ns":5}`, 0, "ok"},
		{"refused", `{"outcome":"refused","volume":"v001","code":"AlreadyExists"}`, 1, "refused"},
		{"unknown", `{"outcome":"unknown","volume":"v001"}`, 3, "unknown"},
		{"ok answer, nonzero exit", `{"outcome":"ok","volume":"v001","layout_id":"` + id + `"}`, 1, "unknown"},
		{"refused answer, exit 0", `{"outcome":"refused","volume":"v001"}`, 0, "unknown"},
		{"ok without a layout id", `{"outcome":"ok","volume":"v001"}`, 0, "unknown"},
		{"another volume", `{"outcome":"ok","volume":"v002","layout_id":"` + id + `"}`, 0, "unknown"},
		{"no answer", ``, 0, "unknown"},
		{"no outcome", `{"volume":"v001"}`, 0, "unknown"},
		{"an outcome outside the three, exit 0", `{"outcome":"maybe","volume":"v001","layout_id":"` + id + `"}`, 0, "unknown"},
	} {
		if _, got := parseV3ctl(c.out, c.code, "v001"); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestChunkOutcome(t *testing.T) {
	for _, c := range []struct {
		name, out string
		code      int
		want      string
	}{
		{"ok", `{"name":"s1"}`, 0, "ok"},
		// Refused only where the product states nothing was applied.
		{"detach aborted after execution started", `{"code":"detach_aborted","message":"x","retryable":true}`, 1, "unknown"},
		{"bad request can follow a remote write", `{"code":"bad_request","message":"x","retryable":false}`, 2, "unknown"},
		// The product's own unknown stays unknown whatever its flag says.
		{"outcome unknown, retryable", `{"code":"outcome_unknown","message":"x","retryable":true}`, 1, "unknown"},
		{"outcome unknown, not retryable", `{"code":"outcome_unknown","message":"x","retryable":false}`, 1, "unknown"},
		// No stated "not applied": unknown, a read of the state decides.
		{"non-retryable without a guarantee", `{"code":"layout_refused","message":"x","retryable":false}`, 1, "unknown"},
		{"retryable", `{"code":"remote_unavailable","message":"x","retryable":true}`, 1, "unknown"},
		{"no body", ``, 1, "unknown"},
		{"body without a code", `{"message":"x"}`, 1, "unknown"},
	} {
		if got, _ := chunkOutcome(chunkDetach, c.out, c.code); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// One row per (operation, code): refused only where that operation's path
// answers the code before any change. The unknown rows are the red controls:
// the same code from an operation, or a path, that can answer it after a
// change stays unknown.
func TestChunkOutcomePerOperation(t *testing.T) {
	body := func(code, msg string) string {
		return `{"code":"` + code + `","message":"` + msg + `","retryable":false}`
	}
	// The product's two not_admitted answers to a volume delete (messages as
	// the CLI prints err.Error()): the reservation refused before persisting,
	// and the HEAD update refused after the reservation committed.
	const beforeReservation = "layout: delete reservation: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until 2026-11-26T10:00:00Z: lease live"
	const afterReservation = "layout: a holder is acting on the volume: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = workspace delete: live until 2026-11-26T10:00:00Z: lease live"
	// A restore can answer after writing a pending record, even if it
	// rolls that record back before answering.
	const foreignRefused = `rpc error: code = FailedPrecondition desc = restore target: layout: snapshot names another volume's chunks: \"v10-s1\"`
	const foreignAfterRecord = `rpc error: code = FailedPrecondition desc = restore target: layout store not ready: layout: snapshot names another volume's chunks: \"v10-s1\"`
	const deletingAfterRecord = "rpc error: code = FailedPrecondition desc = restore target: layout store not ready: layout: volume is being deleted"
	all := []opPath{chunkDetach, chunkSnapshot, chunkSnapDelHolder, chunkSnapDelStore, chunkRestore, chunkRelease, chunkVolumeDelete}
	refused := map[string]map[opPath]string{ // code -> op -> message, for the refused cells
		"snapshot_has_dependents": {},
		"volume_deleting":         {},
		"conflict":                {chunkSnapDelStore: "layout: HEAD generation moved"},
		"target_exists":           {chunkRestore: "create volume: t is bound to another restore request"},
		"target_live":             {chunkRelease: "layout: the dependent's target is live"},
		"not_admitted":            {chunkVolumeDelete: beforeReservation},
		"restore_source_not_own":  {chunkRestore: foreignRefused},
		"snapshot_exists":         {},
		"snapshot_deleting":       {},
		"internal":                {},
	}
	for code, cells := range refused {
		for _, op := range all {
			msg, want := cells[op], tr.OutcomeRefused
			if msg == "" {
				msg, want = "x", tr.OutcomeUnknown
			}
			// The one refusal with a documented effect: the delete of a
			// source whose snapshot has a restore target leaves the name
			// reserved (outcomes.json, its effect).
			if code == "snapshot_has_dependents" && op == chunkVolumeDelete {
				want = tr.OutcomeRefusedEffect
			}
			if got, _ := chunkOutcome(op, body(code, msg), 1); got != want {
				t.Errorf("%s from %s: %s, want %s", code, op, got, want)
			}
		}
	}
	// Red controls named by the side effect they guard against.
	for _, c := range []struct {
		name      string
		op        opPath
		out, want string
	}{
		{"delete refused after its reservation committed", chunkVolumeDelete, body("not_admitted", afterReservation), tr.OutcomeUnknown},
		{"delete: dependents found after the reservation", chunkVolumeDelete, body("snapshot_has_dependents", "layout: a snapshot has dependents"), tr.OutcomeRefusedEffect}, // the name stays reserved: outcomes.json effect
		{"delete: HEAD update lost after the reservation", chunkVolumeDelete, body("conflict", "layout: HEAD generation moved"), tr.OutcomeUnknown},
		{"restore not admitted after the record write (before #710): the target name stays bound", chunkRestore, body("not_admitted", foreignAfterRecord), tr.OutcomeUnknown},
		{"restore not admitted for another reason after the record write", chunkRestore, body("not_admitted", deletingAfterRecord), tr.OutcomeUnknown},
		{"restore not admitted with no text", chunkRestore, body("not_admitted", "x"), tr.OutcomeUnknown},
		{"the foreign-source refusal under another code", chunkRestore, body("internal", foreignRefused), tr.OutcomeUnknown},
		{"the foreign-source text under not_admitted: no text is matched", chunkRestore, body("not_admitted", foreignRefused), tr.OutcomeUnknown},
		{"the foreign-source refusal from another operation", chunkVolumeDelete, body("restore_source_not_own", foreignRefused), tr.OutcomeUnknown},
		{"release lost its update after the tombstone", chunkRelease, body("conflict", "layout: HEAD generation moved"), tr.OutcomeUnknown},
		{"eleventh snapshot: the cut committed", chunkSnapshot, body("internal", "layout: at most 10 per volume"), tr.OutcomeUnknown},
		{"snapshot answered layout_refused: the cut may have committed", chunkSnapshot, body("layout_refused", "x"), tr.OutcomeUnknown},
		{"an unnamed operation gets the common codes only", opPath{}, body("target_exists", "x"), tr.OutcomeUnknown},
		{"the sentinel under another code", chunkVolumeDelete, body("internal", beforeReservation), tr.OutcomeUnknown},
		{"the sentinel from another operation", chunkRestore, body("not_admitted", beforeReservation), tr.OutcomeUnknown},
		{"a refused code with exit 0 is ok", chunkRestore, body("target_exists", "x"), tr.OutcomeOK},
	} {
		code := 1
		if c.want == tr.OutcomeOK {
			code = 0
		}
		if got, _ := chunkOutcome(c.op, c.out, code); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// A negative delete (expect=refused) is one call; any other delete reruns
// while the answer is not_admitted. It runs the frozen copy of the Go
// handler; the declared delete is held equal to it by
// TestDeclaredDeleteEquivalent.
func TestDeleteRetriesNotAdmittedUnlessNegative(t *testing.T) {
	defer func(d time.Duration) { deleteRetryEveryFrozen = d }(deleteRetryEveryFrozen)
	deleteRetryEveryFrozen = time.Millisecond
	live := `{"code":"not_admitted","message":"layout: delete reservation: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until T","retryable":false}`
	horizon := `{"code":"not_admitted","message":"layout: a holder is acting on the volume: workspace delete: live until T","retryable":false}`
	deleted := `{"volume":"v1","state":"deleted"}`
	count := func(f *fakeNode) int {
		n := 0
		for _, c := range f.calls {
			if strings.Contains(c, "volume-delete") {
				n++
			}
		}
		return n
	}
	v, _, e := testVolume()

	neg := e
	neg.expect = tr.OutcomeRefused
	f := (&fakeNode{}).on("volume-delete", fakeAnswer{out: live, code: 1}, ok(deleted))
	if out, res := neg.deleteVolumeFrozen(context.Background(), f, v, "delete-v1", time.Minute); out != tr.OutcomeRefused || count(f) != 1 {
		t.Fatalf("negative delete: %s after %d calls %v; want refused after 1", out, count(f), res)
	}
	// A negative whose answer is the post-reservation not_admitted is still
	// one call, and unknown.
	f = (&fakeNode{}).on("volume-delete", fakeAnswer{out: horizon, code: 1}, ok(deleted))
	if out, _ := neg.deleteVolumeFrozen(context.Background(), f, v, "delete-v1", time.Minute); out != tr.OutcomeUnknown || count(f) != 1 {
		t.Fatalf("negative delete after the reservation: %s after %d calls; want unknown after 1", out, count(f))
	}

	// Red control: an ordinary delete still reruns through not_admitted,
	// whichever of the two it is, and ends with the last answer.
	f = (&fakeNode{}).on("volume-delete", fakeAnswer{out: live, code: 1}, fakeAnswer{out: horizon, code: 1}, ok(deleted))
	out, res := e.deleteVolumeFrozen(context.Background(), f, v, "delete-v1", time.Minute)
	if out != tr.OutcomeOK || count(f) != 3 || len(res["attempts"].([]string)) != 3 {
		t.Fatalf("ordinary delete: %s after %d calls %v; want ok after 3", out, count(f), res)
	}
	// And stops at the bound with the last answer.
	f = (&fakeNode{}).on("volume-delete", fakeAnswer{out: horizon, code: 1})
	if out, _ := e.deleteVolumeFrozen(context.Background(), f, v, "delete-v1", 20*time.Millisecond); out != tr.OutcomeUnknown || count(f) < 2 {
		t.Fatalf("ordinary delete at its bound: %s after %d calls; want unknown after at least 2", out, count(f))
	}
}

// Per runner operation. Red control: the CLI's "nothing done" exits 1, 2 and
// 5 stay unknown for stop and move, which sealed HEAD before the command.
func TestWsOutcome(t *testing.T) {
	want := map[int]string{0: "ok", 1: "unknown", 2: "unknown", 3: "unknown", 4: "unknown", 5: "unknown", 9: "unknown", -1: "unknown"}
	for _, op := range []string{wsStop, wsMove, "", "other"} {
		for _, path := range []string{wsRevoke, wsMoveClean, ""} {
			for code, w := range want {
				if got := wsOutcome(op, path, code); got != w {
					t.Errorf("%q %q exit %d: %s, want %s", op, path, code, got, w)
				}
			}
		}
	}
}

// The delete sentinel fails safe: any change to the product's text makes the
// answer unknown, never refused.
func TestDeleteSentinelFailsSafe(t *testing.T) {
	// The product's text, pinned here independently of the table's row.
	const refusedBeforeChange = "workspace: deletion refused before persistence"
	const prefix = "layout: delete reservation: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: "
	body := func(msg string) string { return `{"code":"not_admitted","message":"` + msg + `","retryable":false}` }
	if got, _ := chunkOutcome(chunkVolumeDelete, body(prefix+refusedBeforeChange+": live until T"), 1); got != tr.OutcomeRefused {
		t.Fatalf("the sentinel as the product writes it: %s, want refused", got)
	}
	for _, changed := range []string{
		"workspace: deletion refused before persisting",
		"workspace: Deletion refused before persistence",
		"workspace:  deletion refused before persistence",
		"workspace: deletion was refused before persistence",
		"deletion refused before persistence", // without its "workspace: " prefix
		"",
	} {
		if got, _ := chunkOutcome(chunkVolumeDelete, body(prefix+changed+": live until T"), 1); got != tr.OutcomeUnknown {
			t.Errorf("changed text %q: %s, want unknown", changed, got)
		}
	}
}

// The declared stop reads the sealed generation of its plain detach: the
// JSON answer on stdout and exactly "sealed HEAD generation: G" on stderr,
// both naming the same generation, for this volume at this epoch; G feeds
// the revoke. Red controls: any other answer ends the stop unknown before
// the revoke.
func TestStopReadsTheSealedGeneration(t *testing.T) {
	stop := func(out, errOut string) (string, map[string]any, *fakeNode) {
		f := (&fakeNode{}).on("delete_controller", ok("deleted 1\n")).on("subsysnqn", ok("end\n")).
			on("ops chunk detach", fakeAnswer{out: out, errOut: errOut}).on("ops workspace revoke", ok("")).
			on("/proc/4242", ok("absent\n")).on("ops workspace show", ok("recorded ACK: r1@2 HEAD generation 7\n"))
		actx, p := deadlineCtx(t, f)
		v, _ := loadVolume(actx, "v1")
		v.Epoch = 2
		saveVolume(actx, v)
		got, err := blockActions.Handler("v3_op_stop")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		for _, r := range historyRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				return got["value"], r.Result, f
			}
		}
		t.Fatal("no complete record")
		return "", nil, nil
	}
	good := `{"volumeID":"v1","headGen":7,"headEpoch":2,"cutLSN":3,"lastWrittenLSN":3}`
	if out, res, f := stop(good, "sealed HEAD generation: 7\n"); out != tr.OutcomeOK || res["sealed_gen"] != float64(7) || !f.issued("--sealed-gen 7 ") {
		t.Fatalf("good detach: %s %v %v", out, res, f.calls)
	}
	for name, c := range map[string][2]string{
		"stderr names another generation": {good, "sealed HEAD generation: 8"},
		"stderr has more":                 {good, "sealed HEAD generation: 7\nwarning"},
		"another volume":                  {strings.Replace(good, `"v1"`, `"v2"`, 1), "sealed HEAD generation: 7"},
		"another epoch":                   {strings.Replace(good, `"headEpoch":2`, `"headEpoch":3`, 1), "sealed HEAD generation: 7"},
		"no generation":                   {strings.Replace(good, `"headGen":7`, `"headGen":0`, 1), "sealed HEAD generation: 0"},
		"not JSON":                        {"sealed", "sealed HEAD generation: 7"},
	} {
		if out, res, f := stop(c[0], c[1]); out != tr.OutcomeUnknown || f.issued("ops workspace revoke") || res["sealed_gen"] != nil {
			t.Errorf("%s: %s %v", name, out, res)
		}
	}
}

// Every shell-special character is quoted; plain words stay bare.
func TestShellQuote(t *testing.T) {
	for _, s := range []string{"v001|r1|0|", "a;b", "a&b", "a>b", "a<b", "(a)", "a*", "a?", "[a]", "~a", "#a", "a!b", "a b", "it's", "$x", "`x`", "a\nb"} {
		q := shellQuote(s)
		if !strings.HasPrefix(q, "'") {
			t.Errorf("%q left bare as %q", s, q)
		}
	}
	for _, s := range []string{"v001", "127.0.0.1:20013", "/root/x-y_z", "nqn.2026-11.io.seaweedfs:vs-v001", "a=b,c@d%e+f"} {
		if q := shellQuote(s); q != s {
			t.Errorf("%q quoted as %q", s, q)
		}
	}
	if q := shellQuote("it's"); q != `'it'\''s'` {
		t.Errorf("embedded quote: %q", q)
	}
}

func TestServing(t *testing.T) {
	ok := vsStatus{VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true}
	if !ok.serving("v001") {
		t.Fatal("a serving primary was not serving")
	}
	for name, st := range map[string]vsStatus{
		"other volume": {VolumeID: "v002", Epoch: 2, Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true},
		"unhealthy":    {VolumeID: "v001", Epoch: 2, AuthorityRole: "primary", FrontendPrimaryReady: true},
		"not primary":  {VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "replica", FrontendPrimaryReady: true},
		"no frontend":  {VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "primary"},
		"epoch zero":   {VolumeID: "v001", Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true},
	} {
		if st.serving("v001") {
			t.Errorf("%s: serving", name)
		}
	}
}

// The table's own rules, on the embedded table: every row has a cite and a
// known outcome; no duplicate (action, path, code); no code refused for a
// call that a row keeps unknown. Each rule has a mutant that must fail it.
func TestOutcomeTableRules(t *testing.T) {
	if _, err := loadOutcomes(outcomesJSON); err != nil {
		t.Fatalf("the embedded table: %v", err)
	}
	if len(outcomes.Rows) == 0 || !strings.HasPrefix(outcomes.ReadAt, "seaweed-block ") {
		t.Fatalf("the embedded table has %d rows, read_at %q", len(outcomes.Rows), outcomes.ReadAt)
	}
	for i, r := range outcomes.Rows {
		if strings.TrimSpace(r.Cite) == "" || (r.Outcome != tr.OutcomeRefused && r.Outcome != tr.OutcomeRefusedEffect && r.Outcome != tr.OutcomeUnknown) {
			t.Errorf("row %d %+v: needs a cite and a refused, refused_effect or unknown outcome", i, r)
		}
	}
	row := func(action, path, code, outcome, cite string) outcomeRow {
		return outcomeRow{Action: action, Path: path, Code: code, Outcome: outcome, Cite: cite}
	}
	for name, rows := range map[string][]outcomeRow{
		"a row without a cite":   {row("restore", "ops chunk restore", "target_exists", "refused", " ")},
		"an outcome outside two": {row("restore", "ops chunk restore", "target_exists", "ok", "x.go:1")},
		"a duplicate row": {
			row("restore", "ops chunk restore", "target_exists", "refused", "x.go:1"),
			row("restore", "ops chunk restore", "target_exists", "refused", "x.go:2"),
		},
		"refused and unknown for one call": {
			row("release", "ops chunk release", "conflict", "refused", "x.go:1"),
			row("release", "*", "conflict", "unknown", "x.go:2"),
		},
		"refused for every action, unknown for one": {
			row("*", "*", "conflict", "refused", "x.go:1"),
			row("release", "ops chunk release", "conflict", "unknown", "x.go:2"),
		},
		"a message rule on an unknown row": {
			{Action: "delete", Path: "ops chunk volume-delete", Code: "not_admitted", Outcome: "unknown", MessageContains: "x", Cite: "x.go:1"},
		},
	} {
		if _, err := loadOutcomes(mutant(t, func(tab *outcomeTable) { tab.Rows = rows })); err == nil {
			t.Errorf("mutant %q loaded", name)
		}
	}
}

// mutant returns the embedded table, changed by f, as JSON.
func mutant(t *testing.T, f func(*outcomeTable)) []byte {
	t.Helper()
	tab, err := loadOutcomes(outcomesJSON)
	if err != nil {
		t.Fatal(err)
	}
	tab.Rows = append([]outcomeRow(nil), tab.Rows...)
	f(&tab)
	b, err := json.Marshal(tab)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// restoreRefusals is the behaviour a table must give: restore's
// not_admitted (the forms after the target's record write) is unknown,
// whatever its text; the typed foreign-source refusal, restore_source_not_own,
// is refused by its code alone.
func restoreRefusals(tab outcomeTable) (notAdmitted, typed string) {
	notAdmitted, _ = chunkOutcomeIn(tab, chunkRestore, `{"code":"not_admitted","message":"rpc error: code = FailedPrecondition desc = restore target: layout: snapshot names another volume's chunks: \"s1\"","retryable":false}`, 1)
	typed, _ = chunkOutcomeIn(tab, chunkRestore, `{"code":"restore_source_not_own","message":"x","retryable":false}`, 1)
	return notAdmitted, typed
}

// Red control: a table that refuses restore's not_admitted (by any text)
// fails, and so does one that keeps restore_source_not_own unknown.
func TestOutcomeTableRedControlRestoreRefusal(t *testing.T) {
	if a, f := restoreRefusals(outcomes); a != tr.OutcomeUnknown || f != tr.OutcomeRefused {
		t.Fatalf("the embedded table: restore not_admitted %s (want unknown), restore_source_not_own %s (want refused)", a, f)
	}
	for name, change := range map[string]func(*outcomeTable){
		"the typed refusal kept unknown": func(tab *outcomeTable) {
			for i, r := range tab.Rows {
				if r.Action == "restore" && r.Code == "restore_source_not_own" {
					tab.Rows[i].Outcome = tr.OutcomeUnknown
				}
			}
		},
		"not_admitted refused": func(tab *outcomeTable) {
			tab.Rows = append(tab.Rows, outcomeRow{Action: "restore", Path: "ops chunk restore", Code: "not_admitted", Outcome: tr.OutcomeRefused, Cite: "x.go:1"})
		},
	} {
		tab, err := loadOutcomes(mutant(t, change))
		if err != nil {
			t.Fatalf("%s: the changed table should load (its rules hold) and fail on behaviour: %v", name, err)
		}
		if a, f := restoreRefusals(tab); a == tr.OutcomeUnknown && f == tr.OutcomeRefused {
			t.Fatalf("%s: the mutant table passes the restore refusal check", name)
		}
	}
	added := mutant(t, func(tab *outcomeTable) {
		tab.Rows = append(tab.Rows, outcomeRow{Action: "restore", Path: "ops chunk restore", Code: "restore_source_not_own", Outcome: "unknown", Cite: "x.go:1"})
	})
	if _, err := loadOutcomes(added); err == nil {
		t.Fatal("a second restore restore_source_not_own row loaded")
	}
}

// The lookup alone: an unknown row wins over a refused one, a message rule
// must hold, and a call the table does not name gets the "*" rows only.
func TestOutcomeLookup(t *testing.T) {
	tab := outcomeTable{Rows: []outcomeRow{
		{Action: "*", Path: "*", Code: "a", Outcome: "refused"},
		{Action: "x", Path: "p", Code: "b", Outcome: "refused", MessageContains: "nothing changed"},
		{Action: "x", Path: "p", Code: "c", Outcome: "refused"},
		{Action: "x", Path: "*", Code: "c", Outcome: "unknown"},
	}}
	for _, c := range []struct {
		op        opPath
		code, msg string
		want      string
	}{
		{opPath{}, "a", "", "refused"},
		{opPath{"y", "q"}, "a", "", "refused"},
		{opPath{"x", "p"}, "b", "so nothing changed here", "refused"},
		{opPath{"x", "p"}, "b", "Nothing changed", "unknown"},
		{opPath{"x", "q"}, "b", "nothing changed", "unknown"},
		{opPath{"x", "p"}, "c", "", "unknown"},
		{opPath{"x", "p"}, "d", "", "unknown"},
	} {
		if got := tab.lookup(c.op, c.code, c.msg); got != c.want {
			t.Errorf("%v %s %q: %s, want %s", c.op, c.code, c.msg, got, c.want)
		}
	}
}

// v3ctlRefusals reads v3ctl's compiled refusal list from its source (v3ctl
// builds inside the product checkout, so the runner cannot import it): one
// "command code contains" entry per refusal, sorted.
func v3ctlRefusals(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "v3ctl/main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	str := func(e ast.Expr) string {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			t.Fatalf("v3ctl refusals: %T is not a string literal", e)
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	var out []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			if len(vs.Names) != 1 || vs.Names[0].Name != "refusals" {
				continue
			}
			for _, kv := range vs.Values[0].(*ast.CompositeLit).Elts {
				kv := kv.(*ast.KeyValueExpr)
				cmd := str(kv.Key)
				for _, e := range kv.Value.(*ast.CompositeLit).Elts {
					r := e.(*ast.CompositeLit)
					sel, ok := r.Elts[0].(*ast.SelectorExpr)
					if len(r.Elts) != 2 || !ok || sel.X.(*ast.Ident).Name != "codes" {
						t.Fatalf("v3ctl refusals: %s entry is not {codes.X, \"text\"}", cmd)
					}
					out = append(out, fmt.Sprintf("%s %s %q", cmd, sel.Sel.Name, str(r.Elts[1])))
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("v3ctl/main.go: no refusals found")
	}
	sort.Strings(out)
	return out
}

// tableV3ctlRefusals is the same list from the table's refused rows on a
// "v3ctl <command>" path; a row whose action is not that command is an error.
func tableV3ctlRefusals(tab outcomeTable) ([]string, error) {
	var out []string
	for _, r := range tab.Rows {
		cmd, ok := strings.CutPrefix(r.Path, "v3ctl ")
		if !ok {
			continue
		}
		if r.Action != cmd {
			return nil, fmt.Errorf("row %s %q: the action must be the v3ctl command", r.Action, r.Path)
		}
		if r.Outcome == tr.OutcomeRefused {
			out = append(out, fmt.Sprintf("%s %s %q", cmd, r.Code, r.MessageContains))
		}
	}
	sort.Strings(out)
	return out, nil
}

// v3ctl's compiled refusals and the table's v3ctl rows agree.
func TestV3ctlRefusalsMatchTheTable(t *testing.T) {
	compiled := v3ctlRefusals(t)
	rows, err := tableV3ctlRefusals(outcomes)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(compiled, "\n") != strings.Join(rows, "\n") {
		t.Fatalf("v3ctl/main.go refuses\n  %s\nthe table refuses\n  %s", strings.Join(compiled, "\n  "), strings.Join(rows, "\n  "))
	}
	// Red control: a table that refuses create's NotFound disagrees.
	tab, err := loadOutcomes(mutant(t, func(tab *outcomeTable) {
		for i, r := range tab.Rows {
			if r.Path == "v3ctl create" && r.Code == "NotFound" {
				tab.Rows[i].Outcome = tr.OutcomeRefused
			}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := tableV3ctlRefusals(tab); strings.Join(m, "\n") == strings.Join(compiled, "\n") {
		t.Fatal("a table refusing create NotFound agrees with v3ctl")
	}
}

// The create answers v3ctl cannot show come before any write are unknown in
// its exit protocol: NotFound is not refused, and FailedPrecondition only
// with the reserved-name text (the same code follows the record write).
func TestV3ctlCreateKeepsUnshownCodesUnknown(t *testing.T) {
	for _, e := range v3ctlRefusals(t) {
		if strings.HasPrefix(e, "create NotFound ") || e == `create FailedPrecondition ""` {
			t.Errorf("v3ctl create refuses %s", e)
		}
	}
	found := false
	for _, e := range v3ctlRefusals(t) {
		found = found || e == `create FailedPrecondition "is being deleted or was deleted; its id is never reused"`
	}
	if !found {
		t.Error("v3ctl create does not refuse the reserved name (a checker requires that refusal)")
	}
}

// The chunk-control answers of a full or busy store (remote_full,
// queue_full, layout_busy, cut_stalled) are typed and retryable, but no
// product line states that the call changed nothing, so each decodes
// unknown. The test asks for more than unknown by absence: each (call,
// code) the product can answer has its own explicit unknown row, the code
// recorded on purpose with its reason (outcomes.json).
func TestChunkStoreFullAndBusyAnswersAreExplicitUnknown(t *testing.T) {
	chunkCut := opPath{"cut", "ops chunk cut"}
	body := func(code, msg string) string {
		return `{"code":"` + code + `","message":"` + msg + `","retryable":true}`
	}
	for _, c := range []struct {
		op        opPath
		code, msg string
	}{
		{chunkCut, "remote_full", "storage: chunk store full: chunkstore: assign: no free volumes left"},
		{chunkSnapshot, "remote_full", "storage: chunk store full: chunkstore: assign: no free volumes left"},
		{chunkCut, "cut_stalled", "storage: cut_stalled"},
		{chunkSnapshot, "cut_stalled", "storage: cut_stalled"},
		{chunkCut, "layout_busy", "layout: another transaction is open: clean(c-1)"},
		{chunkSnapshot, "layout_busy", "layout: another transaction is open: clean(c-1)"},
		{chunkCut, "queue_full", "layout: another transaction is open: pending list queue is full"},
		{chunkSnapshot, "queue_full", "layout: another transaction is open: pending list queue is full"},
		{chunkSnapDelHolder, "layout_busy", "layout: another transaction is open"},
		{chunkSnapDelStore, "layout_busy", "layout: another transaction is open"},
		{chunkSnapDelHolder, "queue_full", "layout: another transaction is open: pending list queue is full"},
		{chunkSnapDelStore, "queue_full", "layout: another transaction is open: pending list queue is full"},
	} {
		if got, _ := chunkOutcome(c.op, body(c.code, c.msg), 1); got != tr.OutcomeUnknown {
			t.Errorf("%s from %s: %s, want unknown", c.code, c.op, got)
		}
		if !outcomes.hasRow(c.op.action, c.op.path, c.code, "unknown") {
			t.Errorf("%s from %s: no explicit unknown row (unknown only by absence)", c.code, c.op)
		}
	}
}

// queue_full on a cut or a snapshot has no product emitter at the pin: only
// the snapshot delete's intent emits it, and the list publication that
// would is called by no product path. Those two rows say so (no_emitter,
// with the code lines), so an answer there is a finding to report, never
// a known environment answer. Exactly those rows carry the mark, and the
// loader refuses the mark on a row that is not unknown or that cites no code.
func TestQueueFullWithoutAnEmitterIsMarked(t *testing.T) {
	var marked []string
	for _, r := range outcomes.Rows {
		if r.NoEmitter != "" {
			marked = append(marked, r.Action+" "+r.Code)
			if r.Outcome != "unknown" || !strings.Contains(r.NoEmitter, ".go:") {
				t.Errorf("%s %s: no_emitter %q on a %s row", r.Action, r.Code, r.NoEmitter, r.Outcome)
			}
		}
	}
	if strings.Join(marked, ", ") != "cut queue_full, snapshot queue_full" {
		t.Errorf("rows marked no_emitter: %v, want the cut and snapshot queue_full rows", marked)
	}
	for name, row := range map[string]string{
		"a refused row": `{"action": "cut", "path": "ops chunk cut", "code": "x", "outcome": "refused", "cite": "a.go:1", "no_emitter": "b.go:2"}`,
		"no code line":  `{"action": "cut", "path": "ops chunk cut", "code": "x", "outcome": "unknown", "cite": "a.go:1", "no_emitter": "nothing calls it"}`,
	} {
		if _, err := loadOutcomes([]byte(`{"product": "p", "read_at": "r", "rows": [` + row + `]}`)); err == nil {
			t.Errorf("red control, %s: loaded", name)
		}
	}
	green := `{"action": "cut", "path": "ops chunk cut", "code": "x", "outcome": "unknown", "cite": "a.go:1", "no_emitter": "b.go:2 (no caller)"}`
	if _, err := loadOutcomes([]byte(`{"product": "p", "read_at": "r", "rows": [` + green + `]}`)); err != nil {
		t.Errorf("green control: %v", err)
	}
}

// cut_busy from a cut is the product's admission refusal: the holder
// answers it before admission (a manual handle limit, a live detach
// handle, the capture lock held), deletes the handle it reserved, and the
// CLI exits 4 only while it holds no cut id. Nothing was cut, so it
// decodes refused, from an explicit row. The same code from a snapshot
// has no such row and stays unknown (the red control).
func TestCutBusyIsTheCutsAdmissionRefusal(t *testing.T) {
	chunkCut := opPath{"cut", "ops chunk cut"}
	busy := `{"code":"cut_busy","message":"storage: cut_busy: handles_full","retryable":true}`
	if got, _ := chunkOutcome(chunkCut, busy, 4); got != tr.OutcomeRefused {
		t.Errorf("cut_busy from a cut: %s, want refused", got)
	}
	if !outcomes.hasRow("cut", "ops chunk cut", "cut_busy", "refused") {
		t.Error("cut_busy from a cut: no explicit refused row")
	}
	if got, _ := chunkOutcome(chunkSnapshot, busy, 4); got != tr.OutcomeUnknown {
		t.Errorf("cut_busy from a snapshot: %s, want unknown", got)
	}
	// The row is keyed on the CLI's exit 4 too: a cut_busy the CLI ends
	// with another exit (after it printed a cut id) never matches it.
	for _, exit := range []int{1, 3} {
		if got, _ := chunkOutcome(chunkCut, busy, exit); got != tr.OutcomeUnknown {
			t.Errorf("cut_busy from a cut with exit %d: %s, want unknown", exit, got)
		}
	}
}

// A row's exit narrows a refusal to the calls that ended with that exit;
// on an unknown row it is refused at load, as message_contains is.
func TestOutcomeRowExitNarrowsARefusalOnly(t *testing.T) {
	const head = `{"product": "block", "read_at": "x", "about": "a", "rows": [`
	ok := head + `{"action": "cut", "path": "ops chunk cut", "code": "busy", "outcome": "refused", "exit": 4, "cite": "x.go:1", "why": "w"}]}`
	tab, err := loadOutcomes([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	p := opPath{"cut", "ops chunk cut"}
	if got, _ := tab.decideExit(p, "busy", "m", 4); got != tr.OutcomeRefused {
		t.Errorf("exit 4: %s, want refused", got)
	}
	if got, _ := tab.decideExit(p, "busy", "m", 1); got != tr.OutcomeUnknown {
		t.Errorf("exit 1: %s, want unknown", got)
	}
	bad := head + `{"action": "cut", "path": "ops chunk cut", "code": "busy", "outcome": "unknown", "exit": 4, "cite": "x.go:1", "why": "w"}]}`
	if _, err := loadOutcomes([]byte(bad)); err == nil || !strings.Contains(err.Error(), "exit narrows a refusal only") {
		t.Errorf("an exit on an unknown row: err %v, want refused at load", err)
	}
}

func TestProductOutcomeRowsDecodeTheirNamedAnswers(t *testing.T) {
	for _, row := range outcomes.Rows {
		t.Run(row.Action+"/"+row.Path+"/"+row.Code+"/"+row.MessageContains, func(t *testing.T) {
			exit := 1
			if row.Exit != nil {
				exit = *row.Exit
			}
			body, err := json.Marshal(map[string]any{"code": row.Code, "message": row.MessageContains})
			if err != nil {
				t.Fatal(err)
			}
			got, code, _, effect := declared.DecodeErrorBody(outcomes.lookupFunc(), row.Action, row.Path, string(body), exit)
			want := row.Outcome
			if row.PendingPin {
				want = tr.OutcomeUnknown
			}
			if got != want || code != row.Code || (effect != nil) != (want == tr.OutcomeRefusedEffect) {
				t.Fatalf("decoded %s %s effect=%v, want %s %s (cite %s)", got, code, effect, want, row.Code, row.Cite)
			}
		})
	}
}

func TestProductPostExecutionAnswersAreNotRefusals(t *testing.T) {
	for _, tc := range []struct{ action, path, code string }{
		{"detach", "ops chunk detach", "detach_aborted"},
		{"snapshot_delete", "POST /chunk/snapshot/delete", "layout_refused"},
		{"snapshot_delete", "POST /chunk/snapshot/delete", "not_found"},
		{"snapshot", "ops chunk snapshot", "snapshot_limit"},
		{"delete", "ops chunk volume-delete", "bad_request"},
		{"snapshot_delete", "ops chunk snapshot-delete", "snapshot_has_dependents"},
		{"snapshot_delete", "ops chunk snapshot-delete", "volume_deleting"},
		{"snapshot_delete", "POST /chunk/snapshot/delete", "layout_busy"},
		{"snapshot_delete", "ops chunk snapshot-delete", "layout_busy"},
		{"snapshot", "ops chunk snapshot", "head_conflict"},
		{"snapshot", "ops chunk snapshot", "no_progress"},
	} {
		t.Run(tc.code+"/"+tc.path, func(t *testing.T) {
			if got := outcomes.lookup(opPath{tc.action, tc.path}, tc.code, ""); got != tr.OutcomeUnknown {
				t.Fatalf("decoded %s, want unknown", got)
			}
		})
	}
}

func TestAuditedAnswersDoNotTriggerAnImplicitResend(t *testing.T) {
	for _, tc := range []struct {
		action string
		path   opPath
		code   string
		exit   int
	}{
		{"v3_op_cut", opPath{"cut", "ops chunk cut"}, "cut_busy", 4},
		{"v3_op_snapshot", chunkSnapshot, "snapshot_limit", 1},
		{"v3_op_snapshot_delete", chunkSnapDelHolder, "layout_busy", 1},
		{"v3_op_snapshot_delete", chunkSnapDelStore, "layout_busy", 1},
		{"v3_op_snapshot_delete", chunkSnapDelHolder, "not_found", 1},
		{"v3_op_snapshot_delete", chunkSnapDelStore, "snapshot_has_dependents", 1},
		{"v3_op_snapshot_delete", chunkSnapDelStore, "volume_deleting", 1},
		{"v3_op_stop", chunkDetach, "detach_aborted", 1},
		{"v3_op_restore", chunkRestore, "restore_source_not_own", 1},
		{"v3_op_retain_policy", opPath{"retain_policy", "ops chunk retain"}, "volume_not_found", 1},
		{"v3_op_release", chunkRelease, "target_live", 1},
		{"v3_op_delete", chunkVolumeDelete, "bad_request", 1},
		{"v3_op_create", opPath{"create", "v3ctl create"}, "AlreadyExists", 1},
	} {
		t.Run(tc.action+"/"+tc.path.path+"/"+tc.code, func(t *testing.T) {
			cls, _ := outcomes.lookupFunc()(tc.path.action, tc.path.path, tc.code, "diagnostic", tc.exit)
			answer := map[string]string{"value": cls, "code": tc.code, "detail": tc.code + ": diagnostic"}
			resends := func(x *declared.Executor) bool {
				again, _, why := x.Rerun(tc.action, nil, 1, 0, answer)
				budget, _ := x.Replay(tc.action, nil, answer)
				return again || why == "place" || budget > 0
			}
			if resends(blockActions) {
				t.Fatal("the audited answer can trigger another attempt")
			}
			for _, action := range blockActions.File.Actions {
				if action.Action != tc.action {
					continue
				}
				// A seeded policy that authorizes this answer must fail the
				// same check. Keep it out of the production declaration.
				action.Retry = &declared.Retry{
					WhileCode: tc.code, MaxAttempts: 2,
					Replay: &declared.SameRequestReplay{Code: tc.code, WithinSeconds: 30, EverySeconds: 1},
				}
				file := *blockActions.File
				file.Actions = []declared.Action{action}
				executor := *blockActions
				executor.File = &file
				if !resends(&executor) {
					t.Fatal("seeded resend escaped detection")
				}
				return
			}
			t.Fatal("action missing from the declaration")
		})
	}
}

func TestRefusedOutcomeRowsCiteTheProductCommit(t *testing.T) {
	productCommit := regexp.MustCompile(`(?i)\bproduct(?: commit)?(?: seaweedfs)? [0-9a-f]{7,40}\b`)
	for _, row := range outcomes.Rows {
		if row.Outcome != tr.OutcomeRefused && row.Outcome != tr.OutcomeRefusedEffect {
			continue
		}
		t.Run(row.Action+"/"+row.Path+"/"+row.Code, func(t *testing.T) {
			if !productCommit.MatchString(row.Cite) {
				t.Fatalf("citation must name the product commit read: %q", row.Cite)
			}
		})
	}
}
