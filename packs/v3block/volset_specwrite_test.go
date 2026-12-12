package v3block

import (
	"fmt"
	"strings"
	"testing"
)

// The volume set's spec of several hundred volumes is larger than one shell
// argument (128 KiB on Linux): v3_vs_spec writes it through specWriteCmds,
// every piece under that bound, and together the pieces are the spec.
func TestVsSpecOfHundredsOfVolumesFitsTheArgumentBound(t *testing.T) {
	s := &vsSet{Root: "/w/vol", Master: "127.0.0.1:1", Filer: "127.0.0.1:2", ChunkPath: "/c"}
	for i := 1; i <= 817; i++ {
		name := fmt.Sprintf("v%03d", i)
		s.Volumes = append(s.Volumes, vsVolume{Name: name, NQN: "nqn.x:" + name, Hosts: vsSpecHosts(12200, i, name)})
	}
	spec := vsClusterSpec(s)
	if len(spec) <= 128<<10 {
		t.Fatalf("the fixture's spec is %d bytes; it must exceed one argument", len(spec))
	}
	cmds := specWriteCmds("/w/cluster-spec.yaml", spec)
	var got strings.Builder
	for i, c := range cmds {
		if len(c) >= 128<<10 {
			t.Errorf("piece %d is %d bytes: more than one argument holds", i, len(c))
		}
		k := strings.Index(c, "<<'V3OP_SPEC_EOF'\n")
		if k < 0 {
			continue // the rename
		}
		got.WriteString(strings.TrimSuffix(c[k+len("<<'V3OP_SPEC_EOF'\n"):], "V3OP_SPEC_EOF\n"))
	}
	if got.String() != spec {
		t.Errorf("the pieces are not the spec (%d bytes, want %d)", got.Len(), len(spec))
	}
}
