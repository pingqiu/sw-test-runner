package v3block

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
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

// planVars runs v3_run_plan with params and answers its vars, or its error.
func planVars(params map[string]string) (map[string]string, error) {
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	_, err := v3RunPlan(context.Background(), actx, tr.Action{Action: "v3_run_plan", Params: params})
	return actx.Vars, err
}

// The failover cell's group split (cut_groups 2): host 0's 2K holders halve
// into group A (the first K of cut_volumes) and group B (the last K), K =
// N/4, the other N/2 bystanders on the root. Group A dials the run's relay
// (P+4), group B a second one (P+5); each group's cut ports are its relay
// port and its holders' data and ctrl, its probe its relay. Every other var
// is the single-group plan's, but for relay B's listener in cut_listeners
// and its port in cut_server_ports.
func TestRunPlanSplitsTheCutVolumesIntoTwoGroups(t *testing.T) {
	base := map[string]string{"port_base": "21000", "run_tag": "l6a", "volumes": "v001 v002 v003 v004 v005 v006 v007 v008", "cut_volumes": "v001 v002 v003 v004"}
	one, err := planVars(base)
	if err != nil {
		t.Fatal(err)
	}
	split := map[string]string{"cut_groups": "2"}
	for k, v := range base {
		split[k] = v
	}
	two, err := planVars(split)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"cut_group_a": "v001 v002", "cut_group_b": "v003 v004",
		"cut_master_a": "10.88.21.1:21004", "cut_master_b": "10.88.21.1:21005", "cut_relay_port_b": "21005",
		"cut_server_ports_a": "21004", "cut_server_ports_b": "21005",
		"cut_host_ports_a": "21010,21011,21020,21021", "cut_host_ports_b": "21030,21031,21040,21041",
		"cut_probe_port_a": "21004", "cut_probe_port_b": "21005",
	}
	for k, w := range want {
		if two[k] != w {
			t.Errorf("%s = %q, want %q", k, two[k], w)
		}
	}
	if two["cut_master_a"] != one["cut_master"] || two["cut_probe_port_a"] != one["cut_probe_port"] {
		t.Errorf("group A is not the run's relay: %q/%q vs %q/%q", two["cut_master_a"], two["cut_probe_port_a"], one["cut_master"], one["cut_probe_port"])
	}
	// A group's cut drops its relay and its holders' data and ctrl only:
	// never weed (P+0..2, gRPC), blockmaster (P+3), NVMe or status.
	for _, g := range []string{"a", "b"} {
		for _, p := range strings.Split(two["cut_server_ports_"+g]+","+two["cut_host_ports_"+g], ",") {
			n, _ := strconv.Atoi(p)
			if off := n - 21000; off < 4 || off > 5 && (off%10 > 1 || off < 10) {
				t.Errorf("group %s cuts port %s", g, p)
			}
		}
	}
	for k, v := range one {
		switch k {
		case "cut_listeners":
			if two[k] != v+" -/10.88.21.1/21005" {
				t.Errorf("cut_listeners %q, want the single plan's and relay B's", two[k])
			}
		case "cut_server_ports":
			if two[k] != v+",21005" {
				t.Errorf("cut_server_ports %q, want the single plan's and relay B's port", two[k])
			}
		default:
			if two[k] != v {
				t.Errorf("%s = %q with the split, %q without", k, two[k], v)
			}
		}
	}
	if len(two) != len(one)+len(want) {
		t.Errorf("%d vars with the split, want %d", len(two), len(one)+len(want))
	}
}

// Without cut_groups the plan is the single-group plan exactly: no group
// var, the cut ports and listeners as before.
func TestRunPlanWithoutCutGroupsIsUnchanged(t *testing.T) {
	v, err := planVars(map[string]string{"port_base": "21000", "run_tag": "t8a", "volumes": "v1 v2", "cut_volumes": "v1"})
	if err != nil {
		t.Fatal(err)
	}
	for k := range v {
		if strings.HasPrefix(k, "cut_group") || strings.HasSuffix(k, "_a") || strings.HasSuffix(k, "_b") {
			t.Errorf("group var %s set without cut_groups", k)
		}
	}
	if v["cut_server_ports"] != "21000,21001,21002,21004,31000,31001,31002" || v["cut_host_ports"] != "21010,21011" || v["cut_probe_port"] != "21004" ||
		v["cut_master"] != "10.88.21.1:21004" || strings.Contains(v["cut_listeners"], "/21005") {
		t.Fatalf("the single-group plan changed: %v", v)
	}
}

// Red: the split refused without cut volumes, with the relay off, with
// another group count, with an odd cut set and with a cut set that is not
// half the volumes.
func TestRunPlanRefusesABadGroupSplit(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"no cut volumes": {"cut_volumes": "", "cut_groups": "2"},
		"relay off":      {"cut_relay": "false"},
		"three groups":   {"cut_groups": "3"},
		"odd cut set":    {"volumes": "v001 v002 v003 v004 v005 v006", "cut_volumes": "v001 v002 v003"},
		"not half":       {"cut_volumes": "v001 v002"},
	} {
		p := map[string]string{"port_base": "21000", "run_tag": "l6a", "volumes": "v001 v002 v003 v004 v005 v006 v007 v008", "cut_volumes": "v001 v002 v003 v004", "cut_groups": "2"}
		for k, v := range extra {
			p[k] = v
		}
		if _, err := planVars(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Review P2-a: overlapping groups (a cut volume named twice: the lengths
// alone pass) are refused before any port is planned, with the reason.
func TestRunPlanRefusesOverlappingGroups(t *testing.T) {
	for name, cut := range map[string]string{
		"both groups the same": "v001 v002 v001 v002",
		"one shared holder":    "v001 v002 v003 v001",
	} {
		p := map[string]string{"port_base": "21000", "run_tag": "l6a", "volumes": "v001 v002 v003 v004 v005 v006 v007 v008", "cut_volumes": cut, "cut_groups": "2"}
		vars, err := planVars(p)
		if err == nil {
			t.Errorf("%s: accepted (group A %q, group B %q)", name, vars["cut_group_a"], vars["cut_group_b"])
			continue
		}
		if !strings.Contains(err.Error(), "named twice in cut_volumes") {
			t.Errorf("%s: refused for another reason: %v", name, err)
		}
	}
	vars := map[string]string{"cut_root_addr": "10.88.21.1"}
	if err := groupPlan(vars, 21000, strings.Fields("v001 v002 v001 v004"), strings.Fields("v001 v002")); err == nil || !strings.Contains(err.Error(), "named twice in volumes") {
		t.Errorf("a volume named twice in volumes: %v", err)
	}
}

// v3_op_spec's group B: host 0 of each cut_volumes_b volume dials
// cut_master_b (relay B); group A keeps cut_master; one without the other,
// a loopback master, or a group B volume that is not cut are refused.
func TestSpecPointsGroupBAtItsOwnRelay(t *testing.T) {
	spec := func() []*opVolume {
		vs, err := specVolumes([]string{"v001", "v002", "v003", "v004"}, 21000, "nqn.x:")
		if err != nil {
			t.Fatal(err)
		}
		if err := placeInNetns(vs, []string{"v001", "v002"}, "cut-l6a", "10.88.21.2", "10.88.21.1:21004"); err != nil {
			t.Fatal(err)
		}
		return vs
	}
	vs := spec()
	if err := groupMaster(vs, []string{"v001", "v002"}, []string{"v002"}, "10.88.21.1:21005"); err != nil {
		t.Fatal(err)
	}
	if vs[0].Hosts[0].Master != "10.88.21.1:21004" || vs[1].Hosts[0].Master != "10.88.21.1:21005" || vs[2].Hosts[0].Master != "" || vs[1].Hosts[1].Master != "" {
		t.Fatalf("masters: %q %q %q %q", vs[0].Hosts[0].Master, vs[1].Hosts[0].Master, vs[2].Hosts[0].Master, vs[1].Hosts[1].Master)
	}
	if err := groupMaster(spec(), []string{"v001", "v002"}, nil, ""); err != nil {
		t.Fatalf("neither given: %v", err)
	}
	for name, c := range map[string]struct {
		b      []string
		master string
	}{
		"no master":     {[]string{"v002"}, ""},
		"no volumes":    {nil, "10.88.21.1:21005"},
		"loopback":      {[]string{"v002"}, "127.0.0.1:21005"},
		"not a cut vol": {[]string{"v003"}, "10.88.21.1:21005"},
	} {
		if err := groupMaster(spec(), []string{"v001", "v002"}, c.b, c.master); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
