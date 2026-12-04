package v3block

// The storm's sampler: one process on the host for the whole step
// (scripts/storm_sample.py, its contract and tests there), a JSON line every
// interval with the host's CPU and memory, each holder of the set (only while
// its pid has the start time attach recorded and holds its status port) and,
// when given, every SeaweedFS_filer* family of the filer's metrics. A value
// not read is null with its why under "absent"; never a zero.

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// stormScripts are the storm's host scripts (not declared actions' scripts:
// those are scripts/), each with its tests under stormscripts/tests.
//
//go:embed stormscripts/*.py
var stormScripts embed.FS

// stormSampleHolder is one holder the sampler reads.
type stormSampleHolder struct {
	Volume string `json:"volume"`
	PID    string `json:"pid"`
	Start  string `json:"start"`  // its start time (owned.go): the identity the sampler checks
	Status string `json:"status"` // host:port of its status server
}

// stormSampleHolders are the set's holders with a recorded pid, in order.
func stormSampleHolders(s *vsSet) []stormSampleHolder {
	var out []stormSampleHolder
	for _, v := range s.Volumes {
		if v.PID != "" {
			out = append(out, stormSampleHolder{Volume: v.Name, PID: v.PID, Start: v.PIDStart, Status: v.host().Status})
		}
	}
	return out
}

// v3VsSample samples the host, the set's holders and the filer every
// interval_seconds (10) for duration_seconds into out (JSON lines, appended)
// on the host. Optional: filer_metrics (the filer's Prometheus metrics URL).
// It fails only when the sampler could not run; what it read is judged by
// the storm's checkers. The samples taken are its value.
func v3VsSample(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_sample")
	if err != nil {
		return nil, err
	}
	secs := actions.ParseInt(requireParam(act, actx, "duration_seconds"), 0)
	every := actions.ParseInt(optionalParam(act, "interval_seconds"), 10)
	out := requireParam(act, actx, "out")
	if secs <= 0 || every <= 0 || out == "" {
		return nil, errors.New("v3_vs_sample: duration_seconds, interval_seconds (> 0) and out are required")
	}
	holders, _ := json.Marshal(stormSampleHolders(s))
	list := out + ".holders.json"
	if _, stderr, code, err := node.Run(ctx, fmt.Sprintf("cat > %s <<'STORM_HOLDERS_EOF'\n%s\nSTORM_HOLDERS_EOF\n", shellQuote(list), holders)); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_sample: holders list %s: code %d %s %v", list, code, setFirstLine(stderr), err)
	}
	script, err := stormScripts.ReadFile("stormscripts/storm_sample.py")
	if err != nil {
		return nil, fmt.Errorf("v3_vs_sample: %w", err)
	}
	cmd := fmt.Sprintf("python3 -I -c %s %s %s %d %d", shellQuote(string(script)), shellQuote(list), shellQuote(out), secs, every)
	if m := optionalParam(act, "filer_metrics"); m != "" {
		cmd += " " + shellQuote(m)
	}
	stdout, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_sample: code %d %s %v", code, setFirstLine(stderr), err)
	}
	n := strings.TrimSpace(stdout)
	if _, err := strconv.Atoi(n); err != nil {
		return nil, fmt.Errorf("v3_vs_sample: sampler answered %q", truncate(stdout, 120))
	}
	actx.Log("  v3_vs_sample: %s samples into %s", n, out)
	return map[string]string{"value": n}, nil
}
