package v3block

import (
	"strconv"
	"testing"
	"time"
)

// A lease lapse counts once the product's barrier has passed: the lease's
// expiry_ns (master wall clock) plus the skew margin, compared with the
// observation's own wall time (FromWallNs + (MonoNs - FromNs)). The host's
// "lease state: expired" shows before the master's expiry: in a 1 h gate run
// the first expired sighting came about 8.6 s before expiry_ns, so sighting +
// 20 s was 7.6 s early and the tail's delete was refused not_admitted ("live
// until" expiry + 20 s). Red control: the sighting-based rule counted the
// lapse 20.9 s after the sighting, before the barrier.
func TestLeaseLapseCountsFromTheMasterExpiryPlusSkew(t *testing.T) {
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(1), Blocks: 8, WorkspaceMaxClockSkew: 20 * time.Second})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_stop", "g1"))
	const wall0 = int64(1796927229600000000) // the sighting's wall time
	const expiry = wall0 + int64(8600*time.Millisecond)
	obs := func(monoNs int64, state string) {
		r := leaseRec("g1", state)
		ws := r.Result["workspace"].(map[string]any)
		ws["text"] = append(ws["text"].([]any), "lease expiry_ns: "+strconv.FormatInt(expiry, 10)+"; host validity_ns at query: 0")
		r.FromNs, r.MonoNs = monoNs-2e9, monoNs
		r.FromWallNs = wall0 + (monoNs - 2e9 - 100e9)
		g.m.Observed(r)
	}
	obs(100e9, "expired")
	obs(120.9e9, "expired") // 20.9 s after the sighting: 7.7 s before expiry + 20 s
	if g.m.vols["g1"].leaseLapsed {
		t.Fatal("the lapse counts 20.9 s after the sighting, before the master's expiry plus the margin")
	}
	obs(129e9, "expired") // 29.0 s after: 0.4 s past expiry + 20 s
	if !g.m.vols["g1"].leaseLapsed {
		t.Fatal("the lapse does not count once the observation's wall time is past expiry plus the margin")
	}
}
