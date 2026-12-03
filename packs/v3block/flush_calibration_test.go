package v3block

import (
	"strings"
	"testing"
)

// v3_flush_calibration measures where the holder's WAL lives: its directory is the holder's --durable-root, by the one
// derivation volumeArgs uses (opEnv.durableRoot), on the volume's current host. calibrate makes that directory as the
// start does and times the flush there; identify (after the start) records its filesystem identity.
func TestFlushCalibrationRunsInTheDurableRoot(t *testing.T) {
	v, h, e := testVolume()
	e.root = "/srv/vols"
	root := e.durableRoot(h)
	args := strings.Join(e.volumeArgs(v, h, 4096), " ")
	if !strings.Contains(args, "--durable-root "+root+" ") {
		t.Fatalf("the holder's --durable-root is not %s: %s", root, args)
	}
	if root != "/srv/vols/"+h.Server {
		t.Fatalf("durable root %q", root)
	}
	cal, err := flushCalibrationCmd(e, h, "calibrate", "/r/cal.sh", "/b/art/flush-calibration.json", 50)
	if err != nil {
		t.Fatal(err)
	}
	if want := "mkdir -p " + shellQuote(root) + " && bash /r/cal.sh " + shellQuote(root) + " /b/art/flush-calibration.json 50"; cal != want {
		t.Fatalf("calibrate:\n got %s\nwant %s", cal, want)
	}
	id, err := flushCalibrationCmd(e, h, "identify", "/r/cal.sh", "/b/art/durable-root.v1.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "bash /r/cal.sh --identify-only " + shellQuote(root) + " /b/art/durable-root.v1.json"; id != want {
		t.Fatalf("identify:\n got %s\nwant %s", id, want)
	}
	for name, c := range map[string]struct {
		mode, script, out string
		runs              int
	}{
		"no mode":           {"", "/r/cal.sh", "/b/o.json", 50},
		"another mode":      {"measure", "/r/cal.sh", "/b/o.json", 50},
		"a relative out":    {"calibrate", "/r/cal.sh", "o.json", 50},
		"no script":         {"calibrate", "", "/b/o.json", 50},
		"too few runs":      {"calibrate", "/r/cal.sh", "/b/o.json", 10},
		"a relative script": {"identify", "cal.sh", "/b/o.json", 0},
	} {
		if _, err := flushCalibrationCmd(e, h, c.mode, c.script, c.out, c.runs); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
