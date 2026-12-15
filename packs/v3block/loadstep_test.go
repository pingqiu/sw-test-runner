package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_load_step writes one observe record load_step {step, edge}: the
// overload judge's step window. Red control: an unknown step or edge is
// refused and writes nothing.
func TestLoadStepRecordsOneObservation(t *testing.T) {
	actx, p := deadlineCtx(t, &fakeNode{})
	want := [][2]string{{"baseline", "start"}, {"baseline", "stop"}, {"1x", "start"}, {"1x", "stop"}, {"2x", "start"}, {"2x", "stop"}}
	for _, w := range want {
		out, err := v3LoadStep(context.Background(), actx, tr.Action{Action: "v3_load_step", Params: map[string]string{"step": w[0], "edge": w[1]}})
		if err != nil {
			t.Fatalf("%v: %v", w, err)
		}
		if out["value"] != w[0]+" "+w[1] {
			t.Errorf("%v: value %q", w, out["value"])
		}
	}
	for _, bad := range []map[string]string{
		{"step": "10x", "edge": "start"}, {"step": "1x", "edge": "begin"}, {"step": "", "edge": "stop"}, {"step": "baseline"},
	} {
		if _, err := v3LoadStep(context.Background(), actx, tr.Action{Action: "v3_load_step", Params: bad}); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	_ = actx.History.Close()
	var got [][2]string
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryEnd {
			continue
		}
		if r.Kind != tr.HistoryObserve || r.Verb != "load_step" {
			t.Fatalf("record %+v: only load_step observations expected", r)
		}
		s, _ := r.Result["step"].(string)
		e, _ := r.Result["edge"].(string)
		got = append(got, [2]string{s, e})
	}
	if len(got) != len(want) {
		t.Fatalf("records %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("records %v, want %v", got, want)
		}
	}
}

// Without a history there is nothing to record into: an error, as every
// typed operation answers.
func TestLoadStepNeedsAHistory(t *testing.T) {
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := v3LoadStep(context.Background(), actx, tr.Action{Params: map[string]string{"step": "1x", "edge": "start"}}); err == nil {
		t.Fatal("no history: accepted")
	}
}

// A step's start record declares its crash (crash: "none", or the declared
// kill "kill <process>..."), recorded as result.crash; with no crash param
// the record is as before. Red controls: a crash on a stop record, or one
// that is neither none nor a kill of named processes, is refused.
func TestLoadStepRecordsTheDeclaredCrash(t *testing.T) {
	actx, p := deadlineCtx(t, &fakeNode{})
	for _, c := range []map[string]string{
		{"step": "baseline", "edge": "start", "crash": "none"},
		{"step": "2x", "edge": "start", "crash": "kill blockvolume:0"},
		{"step": "2x", "edge": "start", "crash": "kill blockvolume:0 blockvolume:2"},
		{"step": "1x", "edge": "start"},
	} {
		if _, err := v3LoadStep(context.Background(), actx, tr.Action{Params: c}); err != nil {
			t.Fatalf("%v: %v", c, err)
		}
	}
	for _, bad := range []map[string]string{
		{"step": "1x", "edge": "stop", "crash": "none"},
		{"step": "1x", "edge": "start", "crash": "boom"},
		{"step": "1x", "edge": "start", "crash": "kill"},
		{"step": "1x", "edge": "start", "crash": "kill blockvolume"},
	} {
		if _, err := v3LoadStep(context.Background(), actx, tr.Action{Params: bad}); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	_ = actx.History.Close()
	var got []any
	for _, r := range historyRecords(t, p) {
		if r.Verb == "load_step" {
			v, has := r.Result["crash"]
			if !has {
				v = "(none recorded)"
			}
			got = append(got, v)
		}
	}
	want := []any{"none", "kill blockvolume:0", "kill blockvolume:0 blockvolume:2", "(none recorded)"}
	if len(got) != len(want) {
		t.Fatalf("crash fields %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("crash fields %v, want %v", got, want)
		}
	}
}
