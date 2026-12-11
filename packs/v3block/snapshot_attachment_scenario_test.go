package v3block

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The committed snapshot-attachment scenario through the real engine with recording
// handlers: every parameter is resolved, the holder gets the attachment flags
// with the scenario's own directory, the modes run in order (P8 before P10,
// so a P10 that stops the run still leaves P8 measured), a failing mode stops
// the run before provenance, and teardown (the writer, then the set) always
// runs. It proves the wiring, not the product.
func TestSnapshotAttachmentScenarioWiring(t *testing.T) {
	for _, fail := range []string{"", "setup", "selftest", "p8", "p10"} {
		t.Run("fail="+fail, func(t *testing.T) {
			s, err := tr.ParseFile("../../scenarios/v3block/snapshot-attachment.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
			var mu sync.Mutex
			var calls []tr.Action
			handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				calls = append(calls, a)
				mu.Unlock()
				if a.Action == "v3_vs_snapattach" && a.Params["mode"] == fail {
					return nil, fmt.Errorf("injected")
				}
				if a.Action == "v3_start_blockmaster" && a.SaveAs != "" {
					actx.Vars[a.SaveAs+"_pid"] = "101"
				}
				if a.Action == "v3_vs_snapattach" && a.Params["mode"] == "setup" {
					actx.Vars["sd_setup_dump_ms"], actx.Vars["sd_setup_att_ms"], actx.Vars["sd_setup_rec_ms"] = "1", "2", "3"
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "emit_provenance", "v3_start_blockmaster", "v3_vs_spec", "v3_vs_create", "v3_vs_attach", "v3_vs_snapattach", "v3_vs_stop"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
			if (res.Status == tr.StatusPass) != (fail == "") {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			seen := map[string]int{}
			var modes []string
			for _, a := range calls {
				seen[a.Action]++
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						t.Errorf("%s param %s unresolved: %q", a.Action, k, v)
					}
				}
				switch a.Action {
				case "v3_vs_spec":
					if a.Params["count"] != "1" || a.Params["spares"] != "80" ||
						a.Params["holder_extra_args"] != "--chunk-snapshot-attachments --chunk-snapshot-attachment-dir=/root/sd-run/att" {
						t.Errorf("spec params %v", a.Params)
					}
				case "v3_vs_snapattach":
					modes = append(modes, a.Params["mode"])
					if a.Params["mode"] == "setup" && (a.Params["att_dir"] != "/root/sd-run/att" || a.Params["writer"] != "/root/sd-run/bin/stamped-writer.py") {
						t.Errorf("setup params %v", a.Params)
					}
				}
			}
			want := map[string]string{
				"":         "setup,selftest,p8,p8,p8,p8,p10,stop",
				"setup":    "setup,stop",
				"selftest": "setup,selftest,stop",
				"p8":       "setup,selftest,p8,stop",
				"p10":      "setup,selftest,p8,p8,p8,p8,p10,stop",
			}[fail]
			if got := strings.Join(modes, ","); got != want {
				t.Errorf("modes %s, want %s", got, want)
			}
			if seen["v3_vs_stop"] != 1 {
				t.Errorf("teardown ran %d times", seen["v3_vs_stop"])
			}
			if (seen["emit_provenance"] == 1) != (fail == "") {
				t.Errorf("provenance emitted %d times (fail=%q)", seen["emit_provenance"], fail)
			}
		})
	}
}
