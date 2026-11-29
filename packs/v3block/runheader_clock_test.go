package v3block

import (
	"context"
	"path/filepath"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// FM's declared-loss clock in the run header: master_same_host is true or
// false, master_clock_offset_ns an int, master_clock_offset_err_ns an int
// at least 0; each is recorded as given, and a value of another form is
// refused with nothing recorded. Both T8 loss scenarios (one machine)
// record master_same_host true.
func TestRunHeaderRecordsTheMasterClock(t *testing.T) {
	run := func(params map[string]string) ([]tr.HistoryRecord, error) {
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		params["product_loop_interval"] = ""
		_, rerr := v3RunHeader(context.Background(), actx, tr.Action{Params: params})
		h.Close()
		var obs []tr.HistoryRecord
		for _, r := range records(t, p) {
			if r.Kind == tr.HistoryObserve {
				obs = append(obs, r)
			}
		}
		return obs, rerr
	}
	recs, err := run(map[string]string{"master_same_host": "false", "master_clock_offset_ns": "-1500000", "master_clock_offset_err_ns": "200000"})
	if err != nil || len(recs) != 1 || recs[0].Result["master_same_host"] != "false" || recs[0].Result["master_clock_offset_ns"] != "-1500000" || recs[0].Result["master_clock_offset_err_ns"] != "200000" {
		t.Fatalf("%+v %v", recs, err)
	}
	for _, bad := range []map[string]string{
		{"master_same_host": "yes"}, {"master_same_host": "True"},
		{"master_clock_offset_ns": "1.5"}, {"master_clock_offset_ns": "{{ x }}"},
		{"master_clock_offset_err_ns": "-1"}, {"master_clock_offset_err_ns": "x"},
	} {
		if recs, err := run(bad); err == nil || len(recs) != 0 {
			t.Errorf("%v accepted: %+v", bad, recs)
		}
	}
	for _, f := range []string{lossScenario, tlsScenario} {
		s, err := tr.ParseFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range s.Phases {
			for _, a := range p.Actions {
				if a.Action == "v3_run_header" {
					n++
					if a.Params["master_same_host"] != "true" {
						t.Errorf("%s: master_same_host %q, want true (one machine)", f, a.Params["master_same_host"])
					}
				}
			}
		}
		if n != 1 {
			t.Errorf("%s: %d run headers", f, n)
		}
	}
}
