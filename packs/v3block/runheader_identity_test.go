package v3block

import (
	"context"
	"path/filepath"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The run's identity, which pairs a chaos cell's fault run with its twin:
// scenario (the scenario file), scenario_sha256 (the hash of its content,
// 64 lowercase hex digits) and box_class (the class of box it ran on),
// optional, recorded as given when set and omitted when empty; an
// unresolved template, a hash that is not 64 lowercase hex digits, or a
// value with spaces is refused with nothing recorded.
func TestRunHeaderRecordsTheRunIdentity(t *testing.T) {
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
	const sum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	recs, err := run(map[string]string{"scenario": "scenarios/v3block/x2-late-mutation.yaml", "scenario_sha256": sum, "box_class": "d4s_v5"})
	if err != nil || len(recs) != 1 || recs[0].Result["scenario"] != "scenarios/v3block/x2-late-mutation.yaml" ||
		recs[0].Result["scenario_sha256"] != sum || recs[0].Result["box_class"] != "d4s_v5" {
		t.Fatalf("%+v %v", recs, err)
	}
	recs, err = run(map[string]string{"scenario": "", "scenario_sha256": "", "box_class": ""})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	for _, k := range []string{"scenario", "scenario_sha256", "box_class"} {
		if _, ok := recs[0].Result[k]; ok {
			t.Errorf("an empty %s is recorded: %+v", k, recs[0].Result)
		}
	}
	for _, bad := range []map[string]string{
		{"scenario_sha256": "{{ scenario_sha256 }}"}, {"scenario_sha256": sum[:40]}, {"scenario_sha256": "0123456789ABCDEF" + sum[16:]},
		{"box_class": "{{ box_class }}"}, {"box_class": "d4s v5"}, {"scenario": "{{ scenario_file }}"}, {"scenario": "a b.yaml"},
	} {
		if recs, err := run(bad); err == nil || len(recs) != 0 {
			t.Errorf("%v accepted: %+v", bad, recs)
		}
	}
}
