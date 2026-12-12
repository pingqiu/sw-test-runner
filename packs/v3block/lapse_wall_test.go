package v3block

import (
	"testing"
	"time"
)

// A stopped volume's lease lapse counts once the runner's monotonic clock has
// advanced 1.5 x skew + 2 s since the first "lease state: expired" sighting
// of the current run of sightings. The status prints "expired" from D -
// skew/2 on, the master admits a delete from D + skew on (D its granted
// deadline): in a 1 h gate run the tail deleted 20.9 s after the first
// sighting (seq 31540 to 31696), 7.6 s before the master admitted it, and
// was refused not_admitted. Red control: the old rule counted the lapse one
// skew after the sighting. A sighting that does not print "expired" ends the
// run and the count starts again.
func TestLeaseLapseCountsFromTheMasterExpiryPlusSkew(t *testing.T) {
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(1), Blocks: 8, WorkspaceMaxClockSkew: 20 * time.Second})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_stop", "g1"))
	obs := func(monoNs int64, state string) bool {
		r := leaseRec("g1", state)
		r.MonoNs = monoNs
		g.m.Observed(r)
		return g.m.vols["g1"].leaseLapsed
	}
	obs(100e9, "expired")
	if obs(120.9e9, "expired") {
		t.Fatal("the lapse counts 20.9 s after the first sighting (the gate run's refused delete)")
	}
	if obs(130e9, "expired") {
		t.Fatal("the lapse counts 30 s after the first sighting, inside the 2 s slack")
	}
	if !obs(132e9, "expired") {
		t.Fatal("the lapse does not count 32 s after the first sighting")
	}
	// A granted sighting between two expired ones restarts the count.
	g, _ = NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(1), Blocks: 8, WorkspaceMaxClockSkew: 20 * time.Second})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_stop", "g1"))
	obs(100e9, "expired")
	obs(110e9, "granted")
	obs(120e9, "expired")
	if obs(140e9, "expired") {
		t.Fatal("the count did not restart at the granted sighting: 40 s after the first, 20 s after the restart")
	}
	if !obs(152e9, "expired") {
		t.Fatal("the lapse does not count 32 s after the restarted run's first sighting")
	}
}
