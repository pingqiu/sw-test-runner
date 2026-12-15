package v3block

import (
	"strings"
	"testing"
)

// The spec and the renewer's volumes file come from one generator: the same
// names, server ids and addresses, every synthetic server registered with the
// loader's address, the real volumes first.
func TestSyntheticSpecAndVolumesFileAgree(t *testing.T) {
	syn, err := syntheticVolumes(3, "10.0.0.9", 40000)
	if err != nil {
		t.Fatal(err)
	}
	spec := "nodes:\n  - server_id: a-v001\n    data_addr: 127.0.0.1:20000\n    ctrl_addr: 127.0.0.1:20001\nvolumes:\n  - id: v001\n    replication_factor: 1\n    placements:\n      - server_id: a-v001\n        replica_id: r1\n"
	got, err := withSynthetic(spec, syn)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  - server_id: syn-s0003\n    data_addr: 10.0.0.9:40004\n    ctrl_addr: 10.0.0.9:40005\n    addr: 10.0.0.9\n",
		"  - id: s0001\n    size_bytes: 1073741824\n    replication_factor: 1\n    placements:\n      - server_id: syn-s0001\n        replica_id: r1\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("spec lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "id: v001") > strings.Index(got, "id: s0001") || strings.Index(got, "a-v001") > strings.Index(got, "syn-s0001") {
		t.Error("the real volumes and nodes must stay first")
	}
	if strings.Count(got, "volumes:\n") != 1 || strings.Count(got, "nodes:\n") != 1 {
		t.Errorf("one nodes and one volumes section:\n%s", got)
	}
	file := volumesFileText(syn[:2])
	if file != "s0001 syn-s0001 10.0.0.9:40000 10.0.0.9:40001\ns0002 syn-s0002 10.0.0.9:40002 10.0.0.9:40003\n" {
		t.Errorf("volumes file:\n%s", file)
	}
}

func TestSyntheticVolumesRefusesBadParams(t *testing.T) {
	for _, c := range []struct {
		n    int
		addr string
		base int
	}{{0, "10.0.0.9", 40000}, {maxSynthetic + 1, "10.0.0.9", 40000}, {3, "127.0.0.1:1", 40000}, {3, "0.0.0.0", 40000}, {3, "10.0.0.9", 65534}, {3, "10.0.0.9", 80}} {
		if _, err := syntheticVolumes(c.n, c.addr, c.base); err == nil {
			t.Errorf("syntheticVolumes(%d, %q, %d) accepted", c.n, c.addr, c.base)
		}
	}
}
