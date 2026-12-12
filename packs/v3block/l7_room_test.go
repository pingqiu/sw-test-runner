package v3block

import (
	"testing"
)

// The 2x step starts with room. The 1x after-load runs for after_duration
// on the 1x add's add_max slots and can fill them, so 2x would start on a
// full store: its fill then measures nothing and the step is not the cell.
// Before the 2x window opens (before its load_step start record, so no 2x
// line reads it and L4's anchor stays the 2x add), a room add brings
// add_max more slots, its own name, directory and ports, only when 1x
// filled the store (full_1x full); otherwise the store still has room.
func TestL7The2xStepStartsWithRoom(t *testing.T) {
	s, idx := l7Parse(t)
	acts := s.Phases[idx["step-2x"]].Actions
	if len(acts) < 2 {
		t.Fatalf("step-2x: %d actions", len(acts))
	}
	room, start := acts[0], acts[1]
	if room.Action != "v3_op_weed_volume_add" {
		t.Fatalf("step-2x first action %s, want the room add before the window", room.Action)
	}
	if start.Action != "v3_load_step" || start.Params["step"] != "2x" || start.Params["edge"] != "start" {
		t.Fatalf("step-2x second action %+v, want the 2x start record", start)
	}
	ap := room.Params
	for k, want := range map[string]string{"name": "weed-volume-room", "weed": "{{ weed }}", "weed_master": "127.0.0.1:{{ weed_master_port }}",
		"dir": "{{ work }}/weed/v-add-room", "max": "{{ add_max }}", "port": "{{ add_port_room }}", "grpc_port": "{{ add_grpc_port_room }}"} {
		if ap[k] != want {
			t.Errorf("room add %s = %q, want %q", k, ap[k], want)
		}
	}
	if room.When == nil || room.When.Var != "full_1x" || room.When.Equals != "full" {
		t.Errorf("room add when %+v, want full_1x equals full", room.When)
	}
	saved := map[string]string{}
	for _, a := range s.Phases[idx["build"]].Actions {
		if a.SaveAs == "add_port_room" || a.SaveAs == "add_grpc_port_room" {
			saved[a.SaveAs] = a.Params["env.OFF"]
		}
	}
	if saved["add_port_room"] != "8" || saved["add_grpc_port_room"] != "9" {
		t.Errorf("room ports saved at offsets %v, want port 8, grpc 9", saved)
	}
}
