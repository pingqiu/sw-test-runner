package v3block

import (
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The lease-lapse margin comes from the generator's own configuration (the
// scenario's workspace_max_clock_skew, a param or var of v3_gen_run), not from
// the run_header record: the generator reads past every record before its own
// gen_header (randomrun Generator.feed, gated), and run_header precedes it, so
// a skew read from run_header was never set in a real run (a 1 h gate run's
// tail deleted at the first expired sighting and was refused not_admitted,
// "lease expiry plus clock-skew margin has not elapsed"). Red control: with no
// skew configured the sighting counts at once, as before.
func TestLeaseMarginComesFromTheGeneratorConfig(t *testing.T) {
	cfg, err := genConfig(tr.Action{Action: "v3_gen_run", Params: map[string]string{
		"seed": "1", "ops": "10", "blocks": "8", "pool": "g1", "workspace_max_clock_skew": "20s"}},
		&tr.ActionContext{Vars: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if g.m.skewNs != 20e9 {
		t.Fatalf("skew from the config: %d ns, want 20 s", g.m.skewNs)
	}
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_stop", "g1"))
	r := leaseRec("g1", "expired")
	r.MonoNs = 100e9
	g.m.Observed(r)
	if g.m.vols["g1"].leaseLapsed {
		t.Fatal("the lapse counts at its first sighting with a 20 s skew configured")
	}
	if _, err := genConfig(tr.Action{Action: "v3_gen_run", Params: map[string]string{
		"seed": "1", "ops": "10", "blocks": "8", "pool": "g1", "workspace_max_clock_skew": "soon"}},
		&tr.ActionContext{Vars: map[string]string{}}); err == nil {
		t.Fatal("a skew that is not a duration is accepted")
	}
}

// The tail's coverage stop reads every written block of the volume first: the
// end sweep reads only serving volumes, so a volume stopped with unread writes
// leaves C1 "written, never read afterwards" (a 1 h gate run: 10 blocks of
// v03). Red control: a volume with no writes is stopped with no reads first.
func TestTailCoverageStopReadsTheVolumeFirst(t *testing.T) {
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(3), Blocks: 8})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"),
		op("v3_op_write", "g1", "lbas", "2 5"))
	g.m.coverRestored = true // the restore step is not this test's subject
	read := map[string]bool{}
	for i := 0; i < 50; i++ {
		o, ok := g.Tail()
		if !ok {
			break
		}
		if o.Action == "v3_op_read" && o.Volume == "g1" {
			for _, b := range splitFields(o.Params["lbas"]) {
				read[b] = true
			}
		}
		if o.Action == "v3_op_stop" && o.Volume == "g1" {
			if !read["2"] || !read["5"] {
				t.Fatalf("g1 stopped before its written blocks 2 and 5 were read (read %v)", read)
			}
			return
		}
		g.Learn(o, answer(o))
	}
	t.Fatal("the tail did not stop g1")
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, c := range s {
		if c == ' ' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(c)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
