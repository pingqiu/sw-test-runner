package v3block

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The run plan derives every name and port another run on the host could
// collide with: the listeners (one per port the run opens, in the root
// namespace for now), the slots its claim holds, its subnet, netns and nft
// table names. The listeners are exactly the daemons' ports and the
// holders' addresses of the cluster spec (specVolumes): one layout.
func TestRunPlanListsEveryListenerAndSlot(t *testing.T) {
	names := []string{"v01", "v02", "v03"}
	v, err := runPlan(21000, len(names), "n1", "/root/m2-run-", "nqn.2026-11.io.seaweedfs:op-")
	if err != nil {
		t.Fatal(err)
	}
	ls := strings.Fields(v["listeners"])
	want := []string{}
	for _, k := range []string{"weed_master_port", "weed_volume_port", "weed_filer_port", "master_port",
		"weed_master_grpc_port", "weed_volume_grpc_port", "weed_filer_grpc_port"} {
		want = append(want, "-/127.0.0.1/"+v[k])
	}
	vs, err := specVolumes(names, 21000, v["nqn_prefix"])
	if err != nil {
		t.Fatal(err)
	}
	for _, vol := range vs {
		for _, h := range vol.Hosts {
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				want = append(want, "-/"+a[:strings.LastIndex(a, ":")]+"/"+a[strings.LastIndex(a, ":")+1:])
			}
		}
	}
	slices.Sort(ls)
	slices.Sort(want)
	if !slices.Equal(ls, want) {
		t.Fatalf("listeners %v, want %v", ls, want)
	}
	if len(slices.Compact(slices.Clone(ls))) != len(ls) {
		t.Fatal("a listener twice")
	}
	for k, w := range map[string]string{"slots": "21 31", "subnet": "10.88.21.0/24", "netns_name": "cut-n1", "nft_table": "cut-n1"} {
		if v[k] != w {
			t.Errorf("%s = %q, want %q", k, v[k], w)
		}
	}
}

// Two runs share a slot exactly when their ports can overlap: runs 1000
// apart (the scenarios' convention) never do; a run whose block crosses a
// slot boundary claims both slots, so a run overlapping either is refused;
// a run whose gRPC ports land in another run's block shares that slot.
func TestRunSlotsShareWhenPortsCanOverlap(t *testing.T) {
	slots := func(pb, n int) []string {
		v, err := runPlan(pb, n, "n1", "/w-", "nqn.x:")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(v["slots"])
	}
	shared := func(a, b []string) bool {
		for _, x := range a {
			if slices.Contains(b, x) {
				return true
			}
		}
		return false
	}
	ports := func(pb, n int) map[int]bool {
		v, _ := runPlan(pb, n, "n1", "/w-", "nqn.x:")
		out := map[int]bool{}
		for _, l := range strings.Fields(v["listeners"]) {
			p, _ := strconv.Atoi(l[strings.LastIndex(l, "/")+1:])
			out[p] = true
		}
		return out
	}
	overlap := func(a, b map[int]bool) bool {
		for p := range a {
			if b[p] {
				return true
			}
		}
		return false
	}
	for _, c := range []struct{ a, b, n int }{
		{21000, 22000, 32}, {21000, 21100, 32}, {21800, 22000, 32}, {21000, 11000, 32}, {21000, 31000, 32}, {20000, 23000, 32},
	} {
		sa, sb := slots(c.a, c.n), slots(c.b, c.n)
		if overlap(ports(c.a, c.n), ports(c.b, c.n)) && !shared(sa, sb) {
			t.Errorf("runs at %d and %d overlap in ports but share no slot (%v, %v)", c.a, c.b, sa, sb)
		}
	}
	if s := slots(21800, 32); !slices.Equal(s, []string{"21", "22", "31"}) {
		t.Errorf("a block crossing a slot boundary: %v", s)
	}
	if shared(slots(21000, 32), slots(22000, 32)) {
		t.Error("runs 1000 apart share a slot")
	}
}

// No two listeners of a run share namespace, address and port, for every
// volume count the plan accepts; one more volume than that is refused.
func TestRunListenersAreUnique(t *testing.T) {
	for n := 1; ; n++ {
		v, err := runPlan(1024, n, "n1", "/w-", "nqn.x:")
		if err != nil {
			if n < 999 {
				t.Fatalf("%d volumes refused: %v", n, err)
			}
			break
		}
		seen := map[string]bool{}
		for _, l := range strings.Fields(v["listeners"]) {
			if seen[l] {
				t.Fatalf("%d volumes: listener %s twice", n, l)
			}
			seen[l] = true
		}
	}
}
