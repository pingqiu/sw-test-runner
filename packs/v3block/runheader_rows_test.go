package v3block

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// headerRun runs v3_run_header with params and returns its observe records.
func headerRun(t *testing.T, params map[string]string) ([]tr.HistoryRecord, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, ok := params["product_loop_interval"]; !ok {
		params["product_loop_interval"] = ""
	}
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

// The run facts the expectation rows read (facts lease and retention): the
// master's lease settings, recorded in ns (workspace_ttl_ns,
// workspace_max_clock_skew_ns), and per volume whether a retention policy
// prunes its snapshots (retention, volume -> bool, from retention_on and
// retention_off). A value of another form is refused with nothing recorded.
func TestRunHeaderRecordsLeaseAndRetention(t *testing.T) {
	recs, err := headerRun(t, map[string]string{"workspace_ttl": "30s", "workspace_max_clock_skew": "20s",
		"retention_on": "sv", "retention_off": "v01 v02"})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	res := recs[0].Result
	if res["workspace_ttl_ns"] != float64(30e9) || res["workspace_max_clock_skew_ns"] != float64(20e9) {
		t.Errorf("lease: %+v", res)
	}
	ret, _ := res["retention"].(map[string]any)
	if len(ret) != 3 || ret["sv"] != true || ret["v01"] != false || ret["v02"] != false {
		t.Errorf("retention: %+v", res["retention"])
	}
	recs, err = headerRun(t, map[string]string{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	for _, k := range []string{"workspace_ttl_ns", "workspace_max_clock_skew_ns", "retention"} {
		if _, ok := recs[0].Result[k]; ok {
			t.Errorf("%s recorded without its params: %+v", k, recs[0].Result)
		}
	}
	for _, bad := range []map[string]string{
		{"workspace_ttl": "30"}, {"workspace_ttl": "-1s"}, {"workspace_max_clock_skew": "0s"}, {"workspace_max_clock_skew": "{{ x }}"},
		{"retention_on": "sv", "retention_off": "sv"}, {"retention_on": "Bad_Name"}, {"retention_off": "{{ gen_pool }}"},
	} {
		if recs, err := headerRun(t, bad); err == nil || len(recs) != 0 {
			t.Errorf("%v accepted: %+v", bad, recs)
		}
	}
}

// The soak's run header carries both facts: its params, resolved from the
// scenario's vars (and the run plan's spare names), record the master's
// lease settings the master is started with, the session volume with
// retention (keep_last) and every pool and spare name without.
func TestRunHeaderSoakCarriesLeaseAndRetention(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)
	runVars := map[string]string{"spare_volumes": "f001 f002"}
	resolve := func(v string) string {
		return tmpl.ReplaceAllStringFunc(v, func(m string) string {
			k := tmpl.FindStringSubmatch(m)[1]
			if x, ok := runVars[k]; ok {
				return x
			}
			return s.Env[k]
		})
	}
	var headers []tr.Action
	skewPassed := false
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_run_header" {
				headers = append(headers, a)
			}
			if strings.Contains(a.Params["cmd"], "bin/blockmaster") && strings.Contains(a.Params["cmd"], `--workspace-max-clock-skew "$SKEW"`) &&
				a.Params["env.SKEW"] == "{{ workspace_max_clock_skew }}" {
				skewPassed = true
			}
		}
	}
	if len(headers) != 1 {
		t.Fatalf("%d run headers in the soak, want 1", len(headers))
	}
	if !skewPassed {
		t.Error("the soak's master is not started with the recorded --workspace-max-clock-skew")
	}
	params := map[string]string{}
	for k, v := range headers[0].Params {
		params[k] = resolve(v)
	}
	recs, err := headerRun(t, params)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	res := recs[0].Result
	if ttl, _ := res["workspace_ttl_ns"].(float64); ttl <= 0 {
		t.Errorf("workspace_ttl_ns %v", res["workspace_ttl_ns"])
	}
	if skew, _ := res["workspace_max_clock_skew_ns"].(float64); skew <= 0 {
		t.Errorf("workspace_max_clock_skew_ns %v", res["workspace_max_clock_skew_ns"])
	}
	ret, _ := res["retention"].(map[string]any)
	sv := s.Env["session_volume"]
	if ret[sv] != true {
		t.Errorf("retention[%s] = %v, want true (keep_last %s)", sv, ret[sv], s.Env["keep_last"])
	}
	names := append(strings.Fields(s.Env["gen_pool"]), strings.Fields(runVars["spare_volumes"])...)
	names = append(names, s.Env["load_volume"])
	for _, n := range names {
		if ret[n] != false {
			t.Errorf("retention[%s] = %v, want false (no retention on the generator's names and the steady load's)", n, ret[n])
		}
	}
	if len(ret) != len(names)+1 {
		t.Errorf("retention names %d volumes, want %d", len(ret), len(names)+1)
	}
}

// Retention that follows a keep count and the session's checkpoint mode:
// retention_keep_last lists volume=keep_last pairs and retention_checkpoint
// the same volumes' checkpoint modes. A volume is recorded true only when
// keep_last > 0 and its mode installs a policy (not "none": the session
// installs no retention policy then). The fact is the declared
// configuration (retention_basis "declared"): the header is written before
// the session installs any policy, whose completion the history keeps.
func TestRunHeaderRetentionFollowsKeepLast(t *testing.T) {
	for _, c := range []struct {
		keep, mode string
		want       bool
	}{{"8", "every", true}, {"1", "per_step", true}, {"0", "every", false}, {"8", "none", false}} {
		recs, err := headerRun(t, map[string]string{"retention_keep_last": "sv=" + c.keep, "retention_checkpoint": "sv=" + c.mode, "retention_off": "v01"})
		if err != nil || len(recs) != 1 {
			t.Fatalf("keep_last %s, checkpoint %s: %+v %v", c.keep, c.mode, recs, err)
		}
		ret, _ := recs[0].Result["retention"].(map[string]any)
		if ret["sv"] != c.want || ret["v01"] != false {
			t.Errorf("keep_last %s, checkpoint %s: retention %+v, want sv %v", c.keep, c.mode, ret, c.want)
		}
		if b := recs[0].Result["retention_basis"]; b != "declared" {
			t.Errorf("retention_basis %v, want declared", b)
		}
	}
	for _, bad := range []map[string]string{
		{"retention_keep_last": "sv", "retention_checkpoint": "sv=every"}, {"retention_keep_last": "sv=x", "retention_checkpoint": "sv=every"},
		{"retention_keep_last": "sv=-1", "retention_checkpoint": "sv=every"},
		{"retention_keep_last": "sv=8", "retention_checkpoint": "sv=every", "retention_off": "sv"},
		// A keep count without its volume's checkpoint mode, a mode for no
		// keep count, and a mode that is not a session mode.
		{"retention_keep_last": "sv=8"}, {"retention_keep_last": "sv=8", "retention_checkpoint": "sv=every v02=none"},
		{"retention_keep_last": "sv=8", "retention_checkpoint": "sv=sometimes"},
	} {
		if recs, err := headerRun(t, bad); err == nil || len(recs) != 0 {
			t.Errorf("%v accepted: %+v", bad, recs)
		}
	}
	// The soak with keep_last 0: the session volume without retention.
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ keep, mode string }{{"0", s.Env["checkpoint"]}, {s.Env["keep_last"], s.Env["checkpoint"]}, {s.Env["keep_last"], "none"}} {
		keep := c.keep
		env := map[string]string{"spare_volumes": "f001"}
		for k, v := range s.Env {
			env[k] = v
		}
		env["keep_last"], env["checkpoint"] = keep, c.mode
		tmpl := regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)
		params := map[string]string{}
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if a.Action == "v3_run_header" {
					for k, v := range a.Params {
						params[k] = tmpl.ReplaceAllStringFunc(v, func(m string) string { return env[tmpl.FindStringSubmatch(m)[1]] })
					}
				}
			}
		}
		recs, err := headerRun(t, params)
		if err != nil || len(recs) != 1 {
			t.Fatalf("soak keep_last %s: %+v %v", keep, recs, err)
		}
		ret, _ := recs[0].Result["retention"].(map[string]any)
		if want := keep != "0" && c.mode != "none"; ret[s.Env["session_volume"]] != want {
			t.Errorf("soak keep_last %s, checkpoint %s: retention[%s] = %v, want %v", keep, c.mode, s.Env["session_volume"], ret[s.Env["session_volume"]], want)
		}
	}
}
