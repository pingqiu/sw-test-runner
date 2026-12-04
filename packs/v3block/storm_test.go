package v3block

import (
	"reflect"
	"strings"
	"testing"
)

// The storm's schedule replays from its seed: the same seed, the same order
// of volumes; another seed, another order. A volume in flight is never handed
// out twice, and none is handed out when all are in flight.
func TestStormPickerReplaysFromTheSeed(t *testing.T) {
	order := func(seed int64) []int {
		p := newStormPicker(10, seed)
		var out []int
		for k := 0; k < 30; k++ {
			i, ok := p.take()
			if !ok {
				t.Fatal("a free volume was not handed out")
			}
			out = append(out, i)
			p.done(i)
		}
		return out
	}
	a, b, c := order(7), order(7), order(8)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("seed 7 gave %v then %v", a, b)
	}
	if reflect.DeepEqual(a, c) {
		t.Fatalf("seeds 7 and 8 gave the same order %v", a)
	}
	p := newStormPicker(4, 1)
	seen := map[int]bool{}
	for k := 0; k < 4; k++ {
		i, ok := p.take()
		if !ok || seen[i] {
			t.Fatalf("take %d: %d %v, already in flight %v", k, i, ok, seen)
		}
		seen[i] = true
	}
	if i, ok := p.take(); ok {
		t.Fatalf("volume %d handed out while every volume is in flight", i)
	}
	p.done(2)
	if i, ok := p.take(); !ok || i != 2 {
		t.Fatalf("after 2 finished: %d %v", i, ok)
	}
}

// A timed command's output gives the window on the host clock, the command's
// own output and its exit code; anything else is not taken for a window.
func TestStormTimedReadsTheWindow(t *testing.T) {
	inv, cmp, body, code, err := stormTimed("1733280000000000001\n{\"ok\":true}\nsecond line\nSTORM_RC=3\n1733280000500000002\n")
	if err != nil || inv != 1733280000000000001 || cmp != 1733280000500000002 || body != "{\"ok\":true}\nsecond line" || code != 3 {
		t.Fatalf("%d %d %q %d %v", inv, cmp, body, code, err)
	}
	for _, bad := range []string{"", "1733280000000000001\nSTORM_RC=0\n", "x\nbody\nSTORM_RC=0\n1733280000500000002", "1733280000000000001\nbody\n1733280000500000002", "1733280000000000001\nbody\n0\n1733280000500000002"} {
		if _, _, _, _, err := stormTimed(bad); err == nil {
			t.Fatalf("%q was read as a window", bad)
		}
	}
	if cmd := stormTimedCommand("sw-block ops chunk snapshot --name 'a b'"); !strings.HasPrefix(cmd, "bash -c ") || !strings.Contains(cmd, "STORM_RC") {
		t.Fatalf("timed command %q", cmd)
	}
}

// Retention keeps the newest and drops the oldest.
func TestStormRetainKeepsTheNewest(t *testing.T) {
	s := []stormSnap{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	kept, drop := stormRetain(s, 3)
	if len(kept) != 3 || kept[0].Name != "b" || len(drop) != 1 || drop[0].Name != "a" {
		t.Fatalf("kept %v drop %v", kept, drop)
	}
	if kept, drop := stormRetain(s[:2], 3); len(kept) != 2 || drop != nil {
		t.Fatalf("under the limit: kept %v drop %v", kept, drop)
	}
}

// Only a verified restore that does not hold its writes counts as
// restore/refused (the action's failure); a product refusal or an unknown at
// an earlier step is counted under that step.
func TestStormCountKeySeparatesIntegrityFromRefusals(t *testing.T) {
	for _, c := range []struct {
		e    stormEvent
		want string
	}{
		{stormEvent{Kind: "restore", Step: "verify", Result: "refused"}, "restore/refused"},
		{stormEvent{Kind: "restore", Result: "ok"}, "restore/ok"},
		{stormEvent{Kind: "restore", Step: "restore", Result: "refused"}, "restore_restore/refused"},
		{stormEvent{Kind: "restore", Step: "attach", Result: "unknown"}, "restore_attach/unknown"},
		{stormEvent{Kind: "snapshot", Result: "unknown"}, "snapshot/unknown"},
	} {
		if got := stormCountKey(c.e); got != c.want {
			t.Fatalf("%+v: %s, want %s", c.e, got, c.want)
		}
	}
}

// Spares are placed in the cluster spec, each on its own ports, and are not
// volumes of the set (nothing creates or attaches them but a restore).
func TestClusterSpecPlacesSpares(t *testing.T) {
	s := &vsSet{}
	for i := 1; i <= 2; i++ {
		name := []string{"", "v001", "v002"}[i]
		s.Volumes = append(s.Volumes, vsVolume{Name: name, Hosts: vsSpecHosts(20000, i, name)})
	}
	s.Spares = append(s.Spares, vsVolume{Name: "vr001", Hosts: vsSpecHosts(20000, 3, "vr001")})
	spec := vsClusterSpec(s)
	if !strings.Contains(spec, "  - id: vr001\n") || !strings.Contains(spec, "server_id: a-vr001") {
		t.Fatalf("spec does not place the spare:\n%s", spec)
	}
	ports := map[string]string{}
	for _, v := range append(s.Volumes, s.Spares...) {
		for _, h := range v.Hosts {
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				if prev, ok := ports[a]; ok {
					t.Fatalf("%s used by %s and %s", a, prev, v.Name)
				}
				ports[a] = v.Name
			}
		}
	}
}
