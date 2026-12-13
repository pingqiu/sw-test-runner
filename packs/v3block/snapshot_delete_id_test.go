package v3block

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// snapshotDeleteReusesAnID says how a declared snapshot delete could send
// an operation id it used before: a variant whose command names a request
// id (a --request-id flag, or a request id in a JSON body), or a retry or
// replay stanza that re-issues the call. "" when none does.
func snapshotDeleteReusesAnID(a declared.Action) string {
	if a.Retry != nil {
		return "the action declares a retry (a re-issue of the same call)"
	}
	for _, v := range a.Variants {
		b, err := json.Marshal(v.Command)
		if err != nil {
			return "variant " + v.Name + ": command unreadable: " + err.Error()
		}
		if s := strings.ToLower(string(b)); strings.Contains(s, "request") {
			return "variant " + v.Name + " names a request id: " + string(b)
		}
	}
	return ""
}

// The runner never sends a snapshot delete with an operation id it used
// before: each call of v3_op_snapshot_delete carries no request id (the
// holder's POST /chunk/snapshot/delete makes a fresh id per request,
// chunk_control.go:1176 newHolderDeleteID; the CLI makes one per invocation
// without --request-id, chunk_b.go:288-289) and the action declares no
// retry or replay. That premise is what lets C6 place a busy (layout_busy)
// or stalled delete by the next observation of its volume: nothing finishes
// a stalled delete operation behind the checker (only the CLI and the
// holder's own request run RunSnapshotDeleteOperation, and neither is sent
// again with its id). Red control: the declaration with a --request-id
// word, a request id in the holder's body, or a retry stanza is caught.
func TestSnapshotDeleteNeverReusesAnOperationID(t *testing.T) {
	var del *declared.Action
	for i := range blockActions.File.Actions {
		if blockActions.File.Actions[i].Action == "v3_op_snapshot_delete" {
			del = &blockActions.File.Actions[i]
		}
	}
	if del == nil || len(del.Variants) < 2 {
		t.Fatal("v3_op_snapshot_delete is not declared with its holder and store variants")
	}
	if why := snapshotDeleteReusesAnID(*del); why != "" {
		t.Fatalf("v3_op_snapshot_delete can resend an operation id: %s", why)
	}
	// The red controls, each a copy of the declaration with one seeded defect.
	mutate := func(f func(a *declared.Action)) declared.Action {
		a := *del
		a.Variants = make([]declared.Variant, len(del.Variants))
		for i, v := range del.Variants {
			v.Command = append([]declared.Word(nil), v.Command...)
			a.Variants[i] = v
		}
		f(&a)
		return a
	}
	for name, a := range map[string]declared.Action{
		"a --request-id word": mutate(func(a *declared.Action) {
			for i := range a.Variants {
				if a.Variants[i].Name == "store" {
					a.Variants[i].Command = append(a.Variants[i].Command, declared.Word{Text: "--request-id"}, declared.Word{Text: "{{volume.name}}-{{name}}"})
				}
			}
		}),
		"a request id in the holder's body": mutate(func(a *declared.Action) {
			seeded := false
			for i := range a.Variants {
				for k, w := range a.Variants[i].Command {
					if a.Variants[i].Name == "holder" && w.JSON["name"] != "" {
						m := map[string]string{"requestID": "{{volume.name}}-{{name}}"}
						for kk, vv := range w.JSON {
							m[kk] = vv
						}
						a.Variants[i].Command[k].JSON, seeded = m, true
					}
				}
			}
			if !seeded {
				t.Fatal("the holder variant has no JSON body with a name to seed beside")
			}
		}),
		"a retry stanza": mutate(func(a *declared.Action) { a.Retry = &declared.Retry{MaxAttempts: 3} }),
	} {
		if snapshotDeleteReusesAnID(a) == "" {
			t.Errorf("red control %s: not caught", name)
		}
	}
}

// The outcome table's first_observation rows are exactly the two typed
// layout_busy rows of a snapshot delete (the holder's route and the CLI),
// each cited at a product commit: the history checker places their answer
// by the first observation of the volume after it, healthy point or not
// (checkers/product_block.py placed_by_first_observation), and that is
// sound only while TestSnapshotDeleteNeverReusesAnOperationID holds. The
// loader refuses the field on a refused row and any other value. Red
// controls: a placement on a refused row, an unknown placement value.
func TestFirstObservationRowsAreTheTypedBusyDeletes(t *testing.T) {
	tab, err := loadOutcomes(outcomesJSON)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range tab.Rows {
		if r.Placement != "first_observation" {
			continue
		}
		got = append(got, r.Action+" "+r.Path+" "+r.Code)
		if !strings.Contains(r.Cite, "read at product commit ") || !strings.Contains(r.Cite, "RunSnapshotDeleteOperation") {
			t.Errorf("%s %q: its cite does not name the product commit and the delete operation's callers: %s", r.Action, r.Path, r.Cite)
		}
	}
	want := []string{"snapshot_delete POST /chunk/snapshot/delete layout_busy", "snapshot_delete ops chunk snapshot-delete layout_busy"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("first_observation rows %q, want %q", got, want)
	}
	for _, bad := range []string{
		`{"action": "a", "path": "p", "code": "c", "outcome": "refused", "cite": "x.go:1", "placement": "first_observation"}`,
		`{"action": "a", "path": "p", "code": "c", "outcome": "unknown", "cite": "x.go:1", "placement": "right_after"}`,
	} {
		if _, err := loadOutcomes([]byte(`{"product": "block", "read_at": "x", "about": "a", "phrases": [], "rows": [` + bad + `]}`)); err == nil {
			t.Errorf("loaded: %s", bad)
		}
	}
}
