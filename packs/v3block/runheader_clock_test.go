package v3block

import (
	"context"
	"path/filepath"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// FM's declared-loss clock in the run header: master_same_host a bool,
// master_clock_offset_ns an int, master_clock_offset_err_ns an int at least
// 0, each recorded typed; a value of another form is refused with nothing
// recorded. Both T8 loss scenarios (one machine)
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
	if err != nil || len(recs) != 1 || recs[0].Result["master_same_host"] != false || recs[0].Result["master_clock_offset_ns"] != float64(-1500000) || recs[0].Result["master_clock_offset_err_ns"] != float64(200000) {
		t.Fatalf("%+v %v", recs, err)
	}
	for _, bad := range []map[string]string{
		{"master_same_host": "yes"}, {"master_same_host": "maybe"},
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

// The builds of record: product_sha (the product commit the run's binaries
// were built from) and runner_sha (the runner checkout's commit), optional,
// recorded as given when set, omitted when empty (the table reads "not
// reported"); a value that is not a hex commit id (7 to 64 hex digits, such
// as an unresolved template) is refused with nothing recorded.
func TestRunHeaderRecordsTheBuilds(t *testing.T) {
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
	const prod, runner = "0123456789abcdef0123456789abcdef01234567", "fedcba9"
	recs, err := run(map[string]string{"product_sha": prod, "runner_sha": runner, "build_tags": "swblock_lab_bigvol", "typed_busy_build": "true", "blockmaster_go_env": "GOFLAGS= GOENV=off GOWORK=off"})
	if err != nil || len(recs) != 1 || recs[0].Result["product_sha"] != prod || recs[0].Result["runner_sha"] != runner || recs[0].Result["build_tags"] != "swblock_lab_bigvol" || recs[0].Result["typed_busy_build"] != true || recs[0].Result["blockmaster_go_env"] != "GOFLAGS= GOENV=off GOWORK=off" {
		t.Fatalf("%+v %v", recs, err)
	}
	recs, err = run(map[string]string{"product_sha": "", "runner_sha": ""})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	for _, k := range []string{"product_sha", "runner_sha"} {
		if _, ok := recs[0].Result[k]; ok {
			t.Errorf("an empty %s is recorded: %+v", k, recs[0].Result)
		}
	}
	for _, bad := range []map[string]string{
		{"typed_busy_build": "true"}, {"product_sha": prod, "typed_busy_build": "true"},
		{"blockmaster_go_env": "GOFLAGS=-overlay=somewhere GOENV=off GOWORK=off"},
		{"product_sha": prod, "typed_busy_build": "maybe", "blockmaster_go_env": "GOFLAGS= GOENV=off GOWORK=off"}, {"product_sha": "{{ product_sha }}"}, {"runner_sha": "ok"}, {"product_sha": "abc12"},
		{"runner_sha": "0123456789ABCDEF0123456789abcdef01234567"}, {"product_sha": prod + " dirty"},
	} {
		if recs, err := run(bad); err == nil || len(recs) != 0 {
			t.Errorf("%v accepted: %+v", bad, recs)
		}
	}
}
