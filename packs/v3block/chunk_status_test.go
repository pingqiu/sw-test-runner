package v3block

import (
	"encoding/json"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_op_chunk_usage is a declared observation (verb chunk_status) of the
// holder's GET /status/chunk?volume=V alone: one step running
// holder_chunk_status.py at the volume's status address in its netns, its
// answer recorded as the typed object chunk (metadata_guard and
// metadata_guard_present among its fields), never a log read. Red
// controls: an action with any other step (a CLI call, a log grep), another
// script, or a read into another field fails.
func TestChunkStatusIsADeclaredHolderOnlyObservation(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	if !r.Has("v3_op_chunk_usage") {
		t.Fatal("v3_op_chunk_usage is not registered")
	}
	for _, a := range blockActions.File.Actions {
		if a.Action != "v3_op_chunk_usage" {
			continue
		}
		if a.Verb != "chunk_status" || a.Kind != "observe" || a.RunsOn != "step_node" || len(a.Steps) != 1 {
			t.Fatalf("v3_op_chunk_usage: verb %q kind %q runs_on %q, %d steps", a.Verb, a.Kind, a.RunsOn, len(a.Steps))
		}
		st := a.Steps[0]
		b, _ := json.Marshal(st.Command)
		for _, want := range []string{`"python3"`, `"-I"`, "packs/v3block/scripts/holder_chunk_status.py", "{{volume.status_addr}}", "{{volume.name}}"} {
			if !strings.Contains(string(b), want) {
				t.Fatalf("v3_op_chunk_usage runs %s, without %s", b, want)
			}
		}
		if strings.Contains(string(b), "sw-block") || strings.Contains(string(b), "journalctl") || strings.Contains(string(b), "grep") {
			t.Fatalf("v3_op_chunk_usage runs %s", b)
		}
		if st.Netns != "{{volume.netns}}" {
			t.Fatalf("v3_op_chunk_usage runs in netns %q", st.Netns)
		}
		if st.Read.Kind != "json_object" || st.Read.Require != "chunk" {
			t.Fatalf("v3_op_chunk_usage read %+v", st.Read)
		}
		if _, ok := st.Read.Fields["chunk"]; !ok || len(st.Read.Fields) != 1 {
			t.Fatalf("v3_op_chunk_usage reads into %v, not chunk", st.Read.Fields)
		}
		if !strings.Contains(st.Cite, "core/host/volume/chunk_control.go") || !strings.Contains(st.Cite, "metadata_guard") {
			t.Fatalf("v3_op_chunk_usage cites %q", st.Cite)
		}
		return
	}
	t.Fatal("v3_op_chunk_usage is not declared in product/actions.json")
}
