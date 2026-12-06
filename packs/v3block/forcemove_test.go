package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The product's texts, as cmd/sw-block/workspace.go prints them.
const (
	fmIssued     = "forced move issued: volume v1 request v1-force-3: r1@3 on a-v1 -> r1@4 on b-v1 (kept HEAD gen 7, remote LSN 1234)\nrestored to the last published image ...\nnext: start volume v1 on b-v1 (this command moved authority only)\n"
	fmRefusedErr = "sw-block ops workspace force-move: refused by the master (nothing moved): rpc error: code = FailedPrecondition desc = forced move barrier\nsw-block ops workspace force-move: admissible at 2026-12-02T00:01:05.5Z, master clock (the lease horizon plus clock skew); wait, there is no bypass\n"
	fmPreviewNo  = "preview (advisory): at master time 2026-12-02T00:00:30Z, may change; admission is re-checked at the move. Nothing was written; this is not a confirmation.\nforced move not admitted: the lease horizon has not passed\nadmissible at 2026-12-02T00:01:05.5Z, master clock\nHEAD now: gen 7, epoch 3, holder a-v1, remote LSN 1234, published at unknown\n"
	fmPreviewYes = "preview (advisory): at master time 2026-12-02T00:02:00Z, may change; admission is re-checked at the move. Nothing was written; this is not a confirmation.\nforced move admitted\nHEAD now: gen 7, epoch 3, holder a-v1, remote LSN 1234, published at unknown\nif moved now: writes with LSN <= 1234 are kept; writes acknowledged after that and before 2026-12-02T00:01:05.5Z, master clock, may be lost\n"
)

// Every answer maps to the outcome and the fields FM reads: an issued move
// is ok with kept_gen and kept_lsn; a barrier refusal is refused with
// reason "barrier", the "admissible at" text in its detail and the time; a
// preview that is not admitted is REFUSED (FM fails a move answered ok
// before the barrier, a dry run included); an answer that does not name
// this move is unknown, never this move.
func TestForceMoveOutcomeMapsTheProductsAnswers(t *testing.T) {
	for _, c := range []struct {
		name           string
		dry            bool
		exit           int
		out, errOut    string
		want, reason   string
		gen, lsn       uint64
		admissibleNs   bool
		detailContains string
	}{
		{name: "issued", exit: 0, out: fmIssued, want: tr.OutcomeOK, gen: 7, lsn: 1234},
		{name: "issued, lost range not proven", exit: 4, out: fmIssued, errOut: "sw-block ops workspace force-move: lost range load failed", want: tr.OutcomeOK, gen: 7, lsn: 1234, detailContains: "not proven"},
		{name: "another volume's move", exit: 0, out: strings.Replace(fmIssued, "volume v1", "volume v2", 1), want: tr.OutcomeUnknown},
		{name: "another request's move", exit: 0, out: strings.Replace(fmIssued, "v1-force-3", "v1-force-9", 1), want: tr.OutcomeUnknown},
		{name: "exit 0 with no issued line", exit: 0, out: "something else\n", want: tr.OutcomeUnknown},
		{name: "the barrier refuses", exit: 1, errOut: fmRefusedErr, want: tr.OutcomeRefused, reason: "barrier", admissibleNs: true, detailContains: "admissible at"},
		{name: "another refusal", exit: 1, errOut: "sw-block ops workspace force-move: refused by the master (nothing moved): epoch mismatch\n", want: tr.OutcomeRefused, reason: "refused"},
		{name: "refused locally", exit: 2, errOut: "bad confirm\n", want: tr.OutcomeRefused, reason: "refused_locally"},
		{name: "unknown", exit: 3, errOut: "outcome unknown: rerun with the SAME --request-id v1-force-3\n", want: tr.OutcomeUnknown},
		{name: "not authorized", exit: 5, want: tr.OutcomeRefused, reason: "not_authorized"},
		{name: "preview not admitted", dry: true, exit: 0, out: fmPreviewNo, want: tr.OutcomeRefused, reason: "barrier", admissibleNs: true, detailContains: "admissible at"},
		{name: "preview admitted", dry: true, exit: 0, out: fmPreviewYes, want: tr.OutcomeOK},
		{name: "preview with no verdict", dry: true, exit: 0, out: "preview (advisory): ...\n", want: tr.OutcomeUnknown},
		{name: "preview call unknown", dry: true, exit: 3, errOut: "the preview failed; nothing was written\n", want: tr.OutcomeUnknown},
	} {
		got, res := forceMoveOutcome(c.dry, "v1", "v1-force-3", c.exit, c.out, c.errOut)
		if got != c.want {
			t.Errorf("%s: outcome %s, want %s (%v)", c.name, got, c.want, res)
			continue
		}
		if c.reason != "" && res["reason"] != c.reason {
			t.Errorf("%s: reason %v, want %s", c.name, res["reason"], c.reason)
		}
		if c.want == tr.OutcomeOK && !c.dry && (res["kept_gen"] != c.gen || res["kept_lsn"] != c.lsn) {
			t.Errorf("%s: kept %v/%v, want %d/%d", c.name, res["kept_gen"], res["kept_lsn"], c.gen, c.lsn)
		}
		if _, ok := res["admissible_at_ns"]; ok != c.admissibleNs {
			t.Errorf("%s: admissible_at_ns present %v, want %v (%v)", c.name, ok, c.admissibleNs, res)
		}
		if d, _ := res["detail"].(string); c.detailContains != "" && !strings.Contains(d, c.detailContains) {
			t.Errorf("%s: detail %q lacks %q", c.name, d, c.detailContains)
		}
	}
}

// The command is the documented one (--confirm-forced V@EPOCH retyped,
// --dry-run only for a preview); a missing parameter is refused before any
// command.
func TestForceMoveArgs(t *testing.T) {
	argv, why := forceMoveArgs("m:9180", "v1", "3", "b-v1", "10.88.1.1:21010", "10.88.1.1:21011", "v1-force-3", true, false)
	if why != "" || strings.Join(argv, " ") != "ops workspace force-move --master m:9180 --volume v1 --target-host b-v1 --target-data 10.88.1.1:21010 --target-ctrl 10.88.1.1:21011 --request-id v1-force-3 --confirm-forced v1@3 --dry-run" {
		t.Fatalf("%q %s", argv, why)
	}
	if argv, _ := forceMoveArgs("m", "v1", "3", "h", "d", "c", "r", false, false); argv[len(argv)-1] == "--dry-run" {
		t.Fatal("a real move carries --dry-run")
	}
	for _, c := range [][7]string{{"", "v1", "3", "h", "d", "c", "r"}, {"m", "v1", "", "h", "d", "c", "r"}, {"m", "v1", "x", "h", "d", "c", "r"}, {"m", "v1", "3", "h", "", "c", "r"}} {
		if _, why := forceMoveArgs(c[0], c[1], c[2], c[3], c[4], c[5], c[6], false, false); why == "" {
			t.Errorf("%v: not refused", c)
		}
	}
}

// Through the history, as FM reads it: verb force_move, args.dry_run a JSON
// boolean, request and confirm; the barrier refusal and the admitted move's
// kept_gen and kept_lsn in the completion; a refused-locally attempt sends
// no command.
func TestForceMoveRecordsTheFMContract(t *testing.T) {
	node := (&fakeNode{}).on("force-move", fakeAnswer{out: fmPreviewNo}, fakeAnswer{errOut: fmRefusedErr, code: 1}, ok(fmIssued))
	actx, p := deadlineCtx(t, node)
	params := func(dry string) map[string]string {
		return map[string]string{"volume": "v1", "epoch": "3", "target_host": "b-v1", "target_data": "10.88.1.1:21010", "target_ctrl": "10.88.1.1:21011", "dry_run": dry}
	}
	for _, dry := range []string{"true", "false", "false"} {
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: params(dry)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "epoch": "3"}}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	var inv, done []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		switch {
		case r.Kind == tr.HistoryInvoke && r.Verb == "force_move":
			inv = append(inv, r)
		case r.Kind == tr.HistoryComplete:
			done = append(done, r)
		}
	}
	if len(inv) != 4 || len(done) != 4 {
		t.Fatalf("invokes %d, completions %d", len(inv), len(done))
	}
	if d, ok := inv[0].Args["dry_run"].(bool); !ok || !d || inv[0].Args["request"] != "v1-force-3" || inv[0].Args["confirm"] != "v1@3" || inv[0].Args["target_host"] != "b-v1" {
		t.Fatalf("dry-run invoke args %v", inv[0].Args)
	}
	if d, ok := inv[1].Args["dry_run"].(bool); !ok || d {
		t.Fatalf("move invoke dry_run %v", inv[1].Args["dry_run"])
	}
	if done[0].Outcome != tr.OutcomeRefused || done[0].Result["reason"] != "barrier" {
		t.Fatalf("preview completion %+v", done[0])
	}
	if done[1].Outcome != tr.OutcomeRefused || done[1].Result["reason"] != "barrier" || !strings.Contains(done[1].Result["detail"].(string), "admissible at") {
		t.Fatalf("barrier completion %+v", done[1])
	}
	if done[2].Outcome != tr.OutcomeOK || done[2].Result["kept_gen"] != float64(7) || done[2].Result["kept_lsn"] != float64(1234) || done[2].Result["new_replica"] != "r1" {
		t.Fatalf("move completion %+v", done[2])
	}
	if done[3].Outcome != tr.OutcomeRefused || done[3].Result["reason"] != "refused_locally" {
		t.Fatalf("refused-locally completion %+v", done[3])
	}
	n := 0
	for _, c := range node.calls {
		if strings.Contains(c, "force-move") {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d force-move commands, want 3 (none for the refused-locally attempt)", n)
	}
}

// The typed answer (`force-move --json`, product #768): the range and the
// kept values from it; the identity only when it carries all three fields;
// a missing field is not recorded; exit 4 is a typed unproven range.
func TestForceMoveTypedAnswer(t *testing.T) {
	issued := `{"admitted":true,"until":"","code":"","move_id":"v1-force-3","kept_gen":9,"kept_lsn":42,"lost_range":{"proven":true,"after_lsn":42,"until":"2026-12-02T00:01:05.5Z"}}`
	got, res := forceMoveTypedOutcome("v1-force-3", 0, issued+"\n", "")
	if got != tr.OutcomeOK || res["kept_gen"] != uint64(9) || res["kept_lsn"] != uint64(42) || res["lost_range_typed"] != true || res["lost_range_proven"] != true ||
		res["lost_after_lsn"] != uint64(42) || res["lost_until_ns"] != int64(1796169665500000000) {
		t.Errorf("the typed range: %s %v", got, res)
	}
	if res["identity_source"] != nil || res["new_epoch"] != nil || res["new_host"] != nil || res["new_replica"] != nil {
		t.Errorf("an identity recorded that the answer does not carry: %v", res)
	}
	withID := strings.TrimSuffix(issued, "}") + `,"new_epoch":4,"new_host":"b-v1","new_replica":"r2"}`
	if _, res := forceMoveTypedOutcome("v1-force-3", 0, withID, ""); res["identity_source"] != "typed" || res["new_epoch"] != uint64(4) || res["new_host"] != "b-v1" || res["new_replica"] != "r2" {
		t.Errorf("the typed identity: %v", res)
	}
	noRange := `{"admitted":true,"until":"","code":"","move_id":"v1-force-3","kept_gen":9,"kept_lsn":42}`
	if _, res := forceMoveTypedOutcome("v1-force-3", 0, noRange, ""); res["lost_range_typed"] != nil || res["lost_until_ns"] != nil {
		t.Errorf("a --json answer without lost_range: %v", res)
	}
	unproven := `{"admitted":true,"until":"","code":"","move_id":"v1-force-3","kept_gen":9,"kept_lsn":42,"lost_range":{"proven":false}}`
	if got, res := forceMoveTypedOutcome("v1-force-3", 4, unproven, "load failed"); got != tr.OutcomeOK || res["lost_range_typed"] != true || res["lost_range_proven"] != false || res["lost_until_ns"] != nil {
		t.Errorf("exit 4: %s %v", got, res)
	}
	// Exit 4 is not proven whatever the answer says: a contradicting
	// proven true is recorded false, with a diagnostic.
	if got, res := forceMoveTypedOutcome("v1-force-3", 4, issued, "load failed"); got != tr.OutcomeOK || res["lost_range_proven"] != false ||
		!strings.Contains(res["detail"].(string), "lost_range.proven true at exit 4: recorded not proven") {
		t.Errorf("exit 4 with proven true: %s %v", got, res)
	}
	// The range's start is recorded as the answer gives it, or not at all
	// (the checkers judge a missing or mismatched start UNKNOWN).
	noStart := strings.Replace(issued, `"after_lsn":42,`, "", 1)
	if _, res := forceMoveTypedOutcome("v1-force-3", 0, noStart, ""); res["lost_after_lsn"] != nil || res["lost_range_proven"] != true {
		t.Errorf("a proven range with no after_lsn: %v", res)
	}
	if _, res := forceMoveTypedOutcome("v1-force-3", 0, strings.Replace(issued, `"after_lsn":42`, `"after_lsn":41`, 1), ""); res["lost_after_lsn"] != uint64(41) || res["kept_lsn"] != uint64(42) {
		t.Errorf("a mismatched after_lsn: %v", res)
	}
	if got, _ := forceMoveTypedOutcome("v1-force-3", 0, strings.Replace(issued, "v1-force-3", "other", 1), ""); got != tr.OutcomeUnknown {
		t.Errorf("another move's answer: %s", got)
	}
	refused := `{"admitted":false,"until":"2026-12-02T00:01:05.5Z","code":"FailedPrecondition"}`
	if got, res := forceMoveTypedOutcome("v1-force-3", 1, refused, fmRefusedErr); got != tr.OutcomeRefused || res["reason"] != "barrier" || res["admissible_at_ns"] != int64(1796169665500000000) {
		t.Errorf("a typed refusal: %s %v", got, res)
	}
	if got, res := forceMoveTypedOutcome("v1-force-3", 1, refused, "refused by the master (nothing moved)\n"); got != tr.OutcomeRefused || res["admissible_at_ns"] != int64(1796169665500000000) {
		t.Errorf("a typed refusal's time from the typed until, not the text: %s %v", got, res)
	}
	// The master's typed reason is recorded from the answer's reason field
	// (a move to a host whose binary is too old), never from the stderr text;
	// an answer without one records none.
	tooOld := `{"admitted":false,"until":"","code":"FailedPrecondition","reason":"BINARY_TOO_OLD"}`
	if got, res := forceMoveTypedOutcome("v1-force-3", 1, tooOld, "refused by the master (nothing moved): ... (binary_too_old)\n"); got != tr.OutcomeRefused || res["typed_reason"] != "BINARY_TOO_OLD" || res["reason"] != "refused" {
		t.Errorf("a typed reason: %s %v", got, res)
	}
	if _, res := forceMoveTypedOutcome("v1-force-3", 1, refused, "... (binary_too_old)\n"); res["typed_reason"] != nil {
		t.Errorf("a reason read from text: %v", res)
	}
	if got, _ := forceMoveTypedOutcome("v1-force-3", 0, "forced move issued: ...", ""); got != tr.OutcomeUnknown {
		t.Errorf("text where JSON was asked: %s", got)
	}
	// A refusal that prints no JSON is still judged by its exit code.
	if got, res := forceMoveTypedOutcome("v1-force-3", 2, "", "bad confirm\n"); got != tr.OutcomeRefused || res["reason"] != "refused_locally" {
		t.Errorf("exit 2 with no JSON: %s %v", got, res)
	}
	if got, res := forceMoveTypedOutcome("v1-force-3", 1, "", fmRefusedErr); got != tr.OutcomeRefused || res["reason"] != "barrier" || res["admissible_at_ns"] != int64(1796169665500000000) {
		t.Errorf("exit 1 with no JSON: %s %v", got, res)
	}
	if got, _ := forceMoveTypedOutcome("v1-force-3", 3, "", "outcome unknown\n"); got != tr.OutcomeUnknown {
		t.Errorf("exit 3: %s", got)
	}
	// An end that does not parse is not recorded as one.
	badEnd := strings.Replace(issued, `"until":"2026-12-02T00:01:05.5Z"`, `"until":"soon"`, 1)
	if got, res := forceMoveTypedOutcome("v1-force-3", 0, badEnd, ""); got != tr.OutcomeOK || res["lost_until_ns"] != nil || res["lost_until_unparsed"] != "soon" {
		t.Errorf("an unparsed end: %s %v", got, res)
	}
	if argv, _ := forceMoveArgs("m", "v1", "3", "b", "d", "c", "r", false, true); argv[len(argv)-1] != "--json" {
		t.Errorf("the typed move's args: %v", argv)
	}
	if argv, _ := forceMoveArgs("m", "v1", "3", "b", "d", "c", "r", true, true); argv[len(argv)-1] != "--dry-run" {
		t.Errorf("a dry run stays the text preview: %v", argv)
	}
}

// Through the history: typed_answer "true" sends --json on the move and
// records the typed range; a typed_answer that is not true or false is
// refused locally with no command sent.
func TestForceMoveTypedThroughTheHistory(t *testing.T) {
	typedIssued := `{"admitted":true,"until":"","code":"","move_id":"v1-force-3","kept_gen":9,"kept_lsn":42,"lost_range":{"proven":true,"after_lsn":42,"until":"2026-12-02T00:01:05.5Z"}}` + "\n"
	node := (&fakeNode{}).on("force-move", ok(typedIssued))
	actx, p := deadlineCtx(t, node)
	params := func(typed string) map[string]string {
		return map[string]string{"volume": "v1", "epoch": "3", "target_host": "b-v1", "target_data": "10.88.1.1:21010", "target_ctrl": "10.88.1.1:21011", "dry_run": "false", "typed_answer": typed}
	}
	for _, typed := range []string{"true", "yes"} {
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: params(typed)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = actx.History.Close()
	var done []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryComplete {
			done = append(done, r)
		}
	}
	if len(done) != 2 {
		t.Fatalf("completions %d", len(done))
	}
	if r := done[0].Result; done[0].Outcome != tr.OutcomeOK || r["lost_range_typed"] != true || r["lost_until_ns"] != float64(1796169665500000000) || r["identity_source"] != nil {
		t.Fatalf("typed move completion %+v", done[0])
	}
	if done[1].Outcome != tr.OutcomeRefused || done[1].Result["reason"] != "refused_locally" {
		t.Fatalf("a misspelt typed_answer %+v", done[1])
	}
	var moves []string
	for _, c := range node.calls {
		if strings.Contains(c, "force-move") {
			moves = append(moves, c)
		}
	}
	if len(moves) != 1 || !strings.HasSuffix(strings.TrimRight(moves[0], "'"), "--json") {
		t.Fatalf("force-move commands %q, want one ending --json", moves)
	}
}

// Every captured value is read from the answer, not assumed: varied values
// (zeros included) come back exactly, the barrier's time is the printed
// one, and an issued line whose numbers do not parse is unknown.
func TestForceMoveCapturesExactValues(t *testing.T) {
	for _, c := range []struct {
		line         string
		exit         int
		gen, lsn, ep uint64
		host, rep    string
		proven       bool
	}{
		{"forced move issued: volume v1 request v1-force-3: r1@3 on a-v1 -> r2@9 on host-b (kept HEAD gen 0, remote LSN 0)\n", 0, 0, 0, 9, "host-b", "r2", true},
		{"forced move issued: volume v1 request v1-force-3: r1@3 on a-v1 -> r1@4 on b-v1 (kept HEAD gen 18446744073709551615, remote LSN 42)\n", 4, 18446744073709551615, 42, 4, "b-v1", "r1", false},
	} {
		got, res := forceMoveOutcome(false, "v1", "v1-force-3", c.exit, c.line, "")
		if got != tr.OutcomeOK || res["kept_gen"] != c.gen || res["kept_lsn"] != c.lsn || res["new_epoch"] != c.ep || res["new_host"] != c.host || res["new_replica"] != c.rep || res["lost_range_proven"] != c.proven {
			t.Errorf("%q: %s %v", c.line, got, res)
		}
	}
	over := "forced move issued: volume v1 request v1-force-3: r1@3 on a-v1 -> r1@4 on b-v1 (kept HEAD gen 18446744073709551616, remote LSN 1)\n"
	if got, res := forceMoveOutcome(false, "v1", "v1-force-3", 0, over, ""); got != tr.OutcomeUnknown {
		t.Errorf("an overflowing generation: %s %v", got, res)
	}
	// The text answer: the readout is never parsed (no typed lost range),
	// and the identity is flagged as the issued line's text.
	readout := "forced move issued: volume v1 request v1-force-3: r1@3 on a-v1 -> r1@4 on b-v1 (kept HEAD gen 7, remote LSN 3)\n" +
		"volume v1 restored to the last published image at an unknown time (no filer time was recorded) (gen 7, LSN 3): writes with LSN <= 3 are preserved; " +
		"writes acknowledged by r1@3 after that and before 2026-12-02T00:01:05.5Z, master clock, may be lost; the upper bound is a time, not an LSN.\n"
	if _, res := forceMoveOutcome(false, "v1", "v1-force-3", 0, readout, ""); res["lost_after_lsn"] != nil || res["lost_until_ns"] != nil || res["lost_range_typed"] != nil ||
		res["identity_source"] != "text" || res["new_epoch"] != uint64(4) {
		t.Errorf("a text answer: %v", res)
	}
	_, res := forceMoveOutcome(false, "v1", "v1-force-3", 1, "", fmRefusedErr)
	if want := int64(1796169665500000000); res["admissible_at_ns"] != want {
		t.Errorf("admissible_at_ns %v, want %d (2026-12-02T00:01:05.5Z)", res["admissible_at_ns"], want)
	}
	_, res = forceMoveOutcome(true, "v1", "v1-force-3", 0, strings.Replace(fmPreviewNo, "00:01:05.5Z", "07:30:00Z", 1), "")
	if want := int64(1796196600000000000); res["admissible_at_ns"] != want {
		t.Errorf("preview admissible_at_ns %v, want %d (2026-12-02T07:30:00Z)", res["admissible_at_ns"], want)
	}
}

// dry_run is exactly true or false: a misspelt, upper-case, unresolved or
// absent value is refused locally and sends no command at all (it must
// never select the real move); each missing parameter alone is refused the
// same way.
func TestForceMoveRefusesBadParamsWithNoCommand(t *testing.T) {
	// A volume outside the run's spec: nothing is taken from its state, so
	// each missing parameter stays missing.
	full := map[string]string{"volume": "vx", "epoch": "3", "target_host": "b-v1", "target_data": "10.88.1.1:21010", "target_ctrl": "10.88.1.1:21011", "dry_run": "true"}
	cases := map[string]map[string]string{}
	for _, bad := range []string{"tru", "TRUE", "True", "1", "{{dry}}", ""} {
		p := map[string]string{}
		for k, v := range full {
			p[k] = v
		}
		p["dry_run"] = bad
		cases["dry_run "+bad] = p
	}
	for _, missing := range []string{"volume", "epoch", "target_host", "target_data", "target_ctrl"} {
		p := map[string]string{}
		for k, v := range full {
			if k != missing {
				p[k] = v
			}
		}
		cases["no "+missing] = p
	}
	for name, params := range cases {
		node := (&fakeNode{}).on("force-move", ok(fmIssued))
		actx, p := deadlineCtx(t, node)
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: params}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		var done []tr.HistoryRecord
		for _, r := range historyRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				done = append(done, r)
			}
		}
		if len(done) != 1 || done[0].Outcome != tr.OutcomeRefused || done[0].Result["reason"] != "refused_locally" {
			t.Errorf("%s: %+v", name, done)
		}
		if node.issued("force-move") {
			t.Errorf("%s: a force-move command was sent", name)
		}
	}
	for _, dry := range []string{"true", "false"} { // the valid values do send one command
		node := (&fakeNode{}).on("force-move", ok(fmPreviewYes), ok(fmIssued))
		actx, _ := deadlineCtx(t, node)
		params := map[string]string{}
		for k, v := range full {
			params[k] = v
		}
		params["dry_run"] = dry
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: params}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		if !node.issued("force-move") || (dry == "true") != node.issued("--dry-run") {
			t.Errorf("dry_run %s: commands %v", dry, node.calls)
		}
	}
}

// In a run with the T8 topology the move takes its target (the volume's
// other host) and epoch from the volume's state, records the target as
// FM's host label with the server id beside it, and an admitted move makes
// the volume host 1's (cur and epoch), keeping host 0's holder for its exit
// record; a dry run and a refusal change nothing.
func TestForceMoveUsesAndUpdatesTheVolumeState(t *testing.T) {
	node := (&fakeNode{}).on("force-move", ok(fmPreviewNo), fakeAnswer{errOut: fmRefusedErr, code: 1}, ok(fmIssued))
	actx, p := deadlineCtx(t, node)
	actx.Vars[cutSpecVar] = "v1"
	v := &opVolume{Name: "v1", Epoch: 3, Cur: 0, PID: "4242", PIDStart: "999", Hosts: []vsHost{
		{Server: "a-v1", Data: "10.88.1.2:21010", Ctrl: "10.88.1.2:21011", Status: "127.0.0.1:21012", NVMe: "10.88.1.2:21013", Netns: "cut-t8a"},
		{Server: "b-v1", Data: "127.0.0.1:21014", Ctrl: "127.0.0.1:21015", Status: "127.0.0.1:21016", NVMe: "127.0.0.1:21017"}},
		Extra: map[string]string{"launch_argv": `["/w/bin/blockvolume","--server-id","a-v1"]`, "exit_file": "/w/log/blockvolume-a-v1.4242.exit"}}
	saveVolume(actx, v)
	seeded, _ := json.Marshal(v)
	// The preview (not admitted) and the refusal leave the whole state as it was.
	for i, dry := range []string{"true", "false", "false"} {
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "dry_run": dry}}); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			after, _ := loadVolume(actx, "v1")
			if got, _ := json.Marshal(after); string(got) != string(seeded) {
				t.Fatalf("call %d (dry_run %s) changed the volume:\n%s\nwas\n%s", i, dry, got, seeded)
			}
		}
	}
	_ = actx.History.Close()
	var inv []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryInvoke && r.Verb == "force_move" {
			inv = append(inv, r)
		}
	}
	if len(inv) != 3 || inv[0].Args["target_host"] != "host1" || inv[0].Args["target_server"] != "b-v1" || inv[0].Args["confirm"] != "v1@3" {
		t.Fatalf("invokes %+v", inv)
	}
	if !node.issued("--target-host b-v1 --target-data 127.0.0.1:21014 --target-ctrl 127.0.0.1:21015") {
		t.Fatalf("the command did not name host 1's endpoints: %v", node.calls)
	}
	// The admitted move: exactly host 1's at the new epoch, with host 0's
	// holder (pid, start, host, command line, exit file) kept for its return.
	want := *v
	want.Cur, want.PID, want.PIDStart = 1, "", "" // the epoch stays 3: host 1's attach must serve above it
	want.Extra = map[string]string{"launch_argv": v.Extra["launch_argv"], "exit_file": v.Extra["exit_file"],
		"moved_from_pid": "4242", "moved_from_start": "999", "moved_from_host": "0",
		"moved_from_argv": v.Extra["launch_argv"], "moved_from_exit_file": v.Extra["exit_file"], "moved_epoch": "4"}
	after, _ := loadVolume(actx, "v1")
	got, _ := json.Marshal(after)
	exp, _ := json.Marshal(&want)
	if string(got) != string(exp) {
		t.Fatalf("volume after the admitted move:\n%s\nwant\n%s", got, exp)
	}
}
