package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_weed_version records one observe record weed_version: the version the
// run's weed binary reports (`WEED version`) beside the scenario's declared
// version. It decides nothing: the overload judge's VERSION line compares
// the two (another version, or none read, is UNKNOWN).
func TestWeedVersionRecordsTheReportedVersion(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  fakeAnswer
		version string
	}{
		{"declared", ok("version 30GB 4.56 2a1b3c4d linux amd64\n"), "4.56"},
		{"another", ok("version 30GB 4.52 9f8e7d6c linux amd64\n"), "4.52"},
		{"no size tag", ok("version 4.56.1 2a1b3c4d linux amd64\n"), "4.56.1"},
		{"unreadable", ok("weed: something else\n"), ""},
		{"not run", fakeAnswer{errOut: "bash: /w/bin/weed: No such file or directory", code: 127}, ""},
	} {
		f := (&fakeNode{}).on("version", c.answer)
		actx, p := deadlineCtx(t, f)
		out, err := v3WeedVersion(context.Background(), actx, tr.Action{Action: "v3_weed_version", Params: map[string]string{"weed": "/w/bin/weed", "declared": "4.56"}})
		_ = actx.History.Close()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rs := historyRecords(t, p)
		if len(rs) != 1 || rs[0].Kind != tr.HistoryObserve || rs[0].Verb != "weed_version" {
			t.Fatalf("%s: records %+v", c.name, rs)
		}
		res := rs[0].Result
		if res["declared"] != "4.56" || res["version"] != c.version || out["version"] != c.version {
			t.Fatalf("%s: result %v, out %v", c.name, res, out)
		}
		if c.answer.code != 0 && res["exit_code"] != float64(c.answer.code) {
			t.Fatalf("%s: exit code not recorded: %v", c.name, res)
		}
		if !f.issued("'/w/bin/weed' version") {
			t.Fatalf("%s: command %q", c.name, f.calls)
		}
	}
}

func TestWeedVersionRefusesABadStep(t *testing.T) {
	for _, p := range []map[string]string{
		{"weed": "weed", "declared": "4.56"},
		{"weed": "/w/bin/weed", "declared": ""},
		{"weed": "/w/bin/weed", "declared": "latest"},
	} {
		actx, _ := deadlineCtx(t, &fakeNode{})
		_, err := v3WeedVersion(context.Background(), actx, tr.Action{Action: "v3_weed_version", Params: p})
		_ = actx.History.Close()
		if err == nil {
			t.Fatalf("%v: accepted", p)
		}
	}
}
