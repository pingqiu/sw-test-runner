package v3block

import (
	"strings"
	"testing"
)

// An ops chunk call whose volume the master cannot resolve was not sent:
// bCommand.run resolves --volume at the master in its refs step
// (cmd/sw-block/chunk_b.go:154; the resolve's error "resolve --%s %q at the
// master: %w", :114) before it opens the catalog (:163): nothing opened,
// nothing written, no operation admitted, and the process ends (product
// faf420c1). The answer stays unknown (a refusal would be judged by C0 and
// C5, which the declaration does not satisfy) and its row declares
// placement not_sent, narrowed by that phrase, which C6 resolves 'did not'.
// One row per runner verb whose command resolves in that step: retain,
// retain_policy, release, snapshot_delete (ops chunk snapshot-delete),
// delete (ops chunk volume-delete). A 24 h soak met it at every master
// kill that fell on a session retirement. Red controls: the loader refuses
// not_sent on a refused row, on a "*" path, and without message_contains;
// cut, snapshot and restore (not through vol.ref) carry no such row.
func TestOpsChunkMasterUnreachableIsDeclaredNotSent(t *testing.T) {
	tab, err := loadOutcomes(outcomesJSON)
	if err != nil {
		t.Fatal(err)
	}
	master := `remote_unavailable: resolve --volume "sv" at the master: rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 127.0.0.1:21003: connect: connection refused"`
	want := map[opPath]bool{{"retain", "ops chunk retain"}: true, {"retain_policy", "ops chunk retain"}: true, {"release", "ops chunk release"}: true,
		{"snapshot_delete", "ops chunk snapshot-delete"}: true, {"delete", "ops chunk volume-delete"}: true}
	got := map[opPath]bool{}
	for _, r := range tab.Rows {
		if r.Placement != "not_sent" {
			continue
		}
		got[opPath{r.Action, r.Path}] = true
		if r.Code != "remote_unavailable" || r.Outcome != "unknown" || r.MessageContains != "at the master: " || !strings.Contains(r.Cite, "chunk_b.go:149-176") {
			t.Errorf("%s %q: not the declared shape: %+v", r.Action, r.Path, r)
		}
	}
	for p := range want {
		if !got[p] {
			t.Errorf("%s %q: no not_sent row", p.action, p.path)
		}
		if d, _ := tab.decide(p, "remote_unavailable", master); d != "unknown" {
			t.Errorf("%s %q: decides %s, want unknown (declared not sent, never refused)", p.action, p.path, d)
		}
	}
	for p := range got {
		if !want[p] {
			t.Errorf("%s %q: an unexpected not_sent row", p.action, p.path)
		}
	}
	for _, bad := range []string{
		`{"action": "a", "path": "p", "code": "c", "outcome": "refused", "cite": "x.go:1", "placement": "not_sent", "message_contains": "at the master: "}`,
		`{"action": "a", "path": "*", "code": "c", "outcome": "unknown", "cite": "x.go:1", "placement": "not_sent", "message_contains": "at the master: "}`,
		`{"action": "a", "path": "p", "code": "c", "outcome": "unknown", "cite": "x.go:1", "placement": "not_sent"}`,
	} {
		if _, err := loadOutcomes([]byte(`{"product": "block", "read_at": "x", "about": "a", "phrases": [{"phrase": "at the master: ", "source": "a.go:1", "pinned_by": null}], "rows": [` + bad + `]}`)); err == nil {
			t.Errorf("loaded: %s", bad)
		}
	}
}
