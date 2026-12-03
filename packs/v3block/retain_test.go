package v3block

import (
	"reflect"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// retainRun runs a declared retain action against one scripted answer of `sw-block ops chunk retain`.
func retainRun(t *testing.T, action string, params map[string]string, a eqAnswer) eqRun {
	t.Helper()
	return runEq(t, blockActions.Handler(action), eqCase{name: action, params: params,
		rules: []eqRule{{"ops chunk retain", []eqAnswer{a}}}}, true)
}

func retainComplete(t *testing.T, r eqRun) tr.HistoryRecord {
	t.Helper()
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete {
			return rec
		}
	}
	t.Fatalf("no completion: %+v", r.records)
	return tr.HistoryRecord{}
}

func retainInvoke(t *testing.T, r eqRun) tr.HistoryRecord {
	t.Helper()
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke {
			return rec
		}
	}
	t.Fatalf("no invocation: %+v", r.records)
	return tr.HistoryRecord{}
}

// v3_op_retain applies the volume's retention policy with the product's command (cmd/sw-block/chunk_b.go:386-424 at
// the pin): its typed answer (the policy, every decision, what it deleted and what the snapshot delete refused) is
// recorded on ok; a failure maps by its JSON error code, never its text.
func TestRetainIsDeclared(t *testing.T) {
	ok := `{"policy":{"keepNewest":8,"keepYoungerNs":0,"keepHourly":0,"keepDaily":0,"keepWeekly":0},` +
		`"decisions":[{"name":"s12","createdNs":12,"class":"","pinned":false,"keep":true,"reasons":["newest"]},` +
		`{"name":"s3","createdNs":3,"class":"","pinned":false,"keep":false,"reasons":["expired"]},` +
		`{"name":"s2","createdNs":2,"class":"","pinned":false,"keep":false,"reasons":["expired"]}],"deleted":["s3"],"refused":["s2"]}` + "\n"
	r := retainRun(t, "v3_op_retain", map[string]string{"volume": "v1", "timeout_seconds": "300"}, eqAnswer{out: ok})
	if r.err != nil || r.ret["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v %v", r.ret, r.err, r.records)
	}
	cmd := strings.Join(r.calls, "\n")
	for _, want := range []string{"/w/bin/sw-block ops chunk retain --volume v1 --master 127.0.0.1:9333 --chunk-filer 127.0.0.1:18888 --chunk-path /chunks --timeout 300s"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("not the product's command %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "--dry-run") || strings.Contains(cmd, "--set-policy") {
		t.Fatalf("an apply pass with a dry-run or policy flag: %s", cmd)
	}
	inv, c := retainInvoke(t, r), retainComplete(t, r)
	if inv.Verb != "retain" || inv.Op != "SnapshotRemoval.DeleteSnap" || inv.Volume != "v1" || inv.Args["timeout_seconds"] != float64(300) {
		t.Errorf("invocation %+v", inv)
	}
	if c.Outcome != tr.OutcomeOK || !reflect.DeepEqual(c.Result["deleted"], []any{"s3"}) || !reflect.DeepEqual(c.Result["refused"], []any{"s2"}) {
		t.Errorf("completion %+v", c)
	}
	if d, _ := c.Result["decisions"].([]any); len(d) != 3 {
		t.Errorf("decisions %v", c.Result["decisions"])
	}
	if p, _ := c.Result["policy"].(map[string]any); p["keepNewest"] != float64(8) {
		t.Errorf("policy %v", c.Result["policy"])
	}
	for name, c := range map[string]struct {
		a    eqAnswer
		want string
	}{
		"the master does not know the volume": {chunkErr("volume_not_found", "resolve"), tr.OutcomeRefused},
		"a HEAD lost mid-pass":                {chunkErr("conflict", "lost"), tr.OutcomeUnknown},
		"its deadline":                        {chunkErr("deadline_exceeded", "slow"), tr.OutcomeUnknown},
		"an internal error":                   {chunkErr("internal", "x"), tr.OutcomeUnknown},
		"no error body":                       {eqAnswer{out: "{}", code: 1}, tr.OutcomeUnknown},
	} {
		r := retainRun(t, "v3_op_retain", map[string]string{"volume": "v1"}, c.a)
		if r.err != nil || r.ret["value"] != c.want {
			t.Errorf("%s: %v %v, want %s", name, r.ret, r.err, c.want)
		}
	}
	// its timeout is the step's, never above the product's own 5 min nor the runner's deadline
	if r := retainRun(t, "v3_op_retain", map[string]string{"volume": "v1", "timeout_seconds": "301"}, eqAnswer{out: ok}); r.err == nil {
		t.Error("a timeout over 300 s accepted")
	}
	found := false
	for _, a := range blockActions.File.Actions {
		if a.Action == "v3_op_retain" {
			found = true
			for _, v := range a.Variants {
				if v.RunnerDeadlineSeconds <= 300 {
					t.Errorf("the runner deadline %d s is not above the --timeout's 300 s", v.RunnerDeadlineSeconds)
				}
			}
		}
	}
	if !found {
		t.Error("v3_op_retain is not declared")
	}
}

// v3_op_retain_policy stores the --keep-* policy (--set-policy, chunk_b.go:409-415): explicit flags, every one.
func TestRetainPolicyIsDeclared(t *testing.T) {
	ok := `{"volume":"v1-01234567","policy":{"keepNewest":8,"keepYoungerNs":0,"keepHourly":0,"keepDaily":0,"keepWeekly":0},"policySet":true}` + "\n"
	r := retainRun(t, "v3_op_retain_policy", map[string]string{"volume": "v1", "keep_newest": "8", "keep_younger_seconds": "0"}, eqAnswer{out: ok})
	if r.err != nil || r.ret["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v %v", r.ret, r.err, r.records)
	}
	cmd := strings.Join(r.calls, "\n")
	want := "/w/bin/sw-block ops chunk retain --volume v1 --set-policy --keep-newest 8 --keep-younger 0s --keep-hourly 0 --keep-daily 0 --keep-weekly 0 " +
		"--master 127.0.0.1:9333 --chunk-filer 127.0.0.1:18888 --chunk-path /chunks --timeout 30s"
	if !strings.Contains(cmd, want) {
		t.Fatalf("not %q:\n%s", want, cmd)
	}
	inv, c := retainInvoke(t, r), retainComplete(t, r)
	if inv.Verb != "retain_policy" || inv.Args["keep_newest"] != float64(8) || inv.Args["keep_younger_seconds"] != float64(0) {
		t.Errorf("invocation %+v", inv)
	}
	if c.Result["policy_set"] != true {
		t.Errorf("completion %+v", c)
	}
	for name, c := range map[string]struct {
		a    eqAnswer
		want string
	}{
		"the master does not know the volume": {chunkErr("volume_not_found", "resolve"), tr.OutcomeRefused},
		"an invalid policy":                   {chunkErr("invalid_policy", "negative"), tr.OutcomeUnknown},
		"a lost write":                        {chunkErr("conflict", "lost"), tr.OutcomeUnknown},
	} {
		r := retainRun(t, "v3_op_retain_policy", map[string]string{"volume": "v1", "keep_newest": "8"}, c.a)
		if r.err != nil || r.ret["value"] != c.want {
			t.Errorf("%s: %v %v, want %s", name, r.ret, r.err, c.want)
		}
	}
	if r := retainRun(t, "v3_op_retain_policy", map[string]string{"volume": "v1", "keep_newest": "-1"}, eqAnswer{out: ok}); r.err == nil {
		t.Error("a negative count accepted")
	}
}
