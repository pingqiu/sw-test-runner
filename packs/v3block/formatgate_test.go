package v3block

import (
	"reflect"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The finalize's answers as the product's CLI prints them (product #933,
// cmd/sw-block/cluster_format.go runClusterFinalizeFormat; the refusal's
// text from core/host/master/format_gate.go errFormatHostsTooOld): ok raised
// now, ok already, the typed refusal naming each host, and every other
// answer unknown or refused locally. Red controls: an exit 1 whose text is
// not the hosts refusal (an unreachable master, a failed write) is unknown,
// never refused; an exit 0 that names no level is unknown; a refusal line
// with extra text after it is not the refusal.
func TestFinalizeFormatOutcomeMapsTheProductsAnswers(t *testing.T) {
	const refused = "sw-block: cluster finalize-format: format finalize refused: registered hosts do not read format level 1: " +
		"a-v1 (process 127.0.0.1:21021 of v1 (reads level 0)), b-v1 (no report), b-v2 (process inc-1 of v2 (reads level 0), inc-2 of v9 (reads level 0)); " +
		"upgrade each one, or retire it (sw-block cluster retire-host)\n"
	for name, c := range map[string]struct {
		exit           int
		stdout, stderr string
		want           string
		res            map[string]any
	}{
		"raised": {0, "format level 1 finalized: v1.0.x binaries now refuse this cluster's stores\n", "", tr.OutcomeOK,
			map[string]any{"exit": 0, "format_level": 1, "already": false}},
		"already": {0, "format level 1 (already finalized; nothing written)\n", "", tr.OutcomeOK,
			map[string]any{"exit": 0, "format_level": 1, "already": true}},
		"hosts too old": {1, "", refused, tr.OutcomeRefused,
			map[string]any{"exit": 1, "reason": "hosts_too_old", "hosts_too_old": []string{"a-v1", "b-v1", "b-v2"}, "hosts_no_report": []string{"b-v1"},
				"detail": "format finalize refused: registered hosts do not read format level 1: a-v1 (process 127.0.0.1:21021 of v1 (reads level 0)), b-v1 (no report), b-v2 (process inc-1 of v2 (reads level 0), inc-2 of v9 (reads level 0)); upgrade each one, or retire it (sw-block cluster retire-host)"}},
		"unreachable": {1, "", "sw-block: cluster finalize-format: dial m:1: connection refused\n", tr.OutcomeUnknown,
			map[string]any{"exit": 1, "detail": "sw-block: cluster finalize-format: dial m:1: connection refused"}},
		"write failed": {1, "", "sw-block: cluster finalize-format: format finalize: attestation: disk full\n", tr.OutcomeUnknown,
			map[string]any{"exit": 1, "detail": "sw-block: cluster finalize-format: format finalize: attestation: disk full"}},
		"refusal with a tail": {1, "", refused[:len(refused)-1] + " and more\n", tr.OutcomeUnknown, nil},
		"no level":            {0, "done\n", "", tr.OutcomeUnknown, map[string]any{"exit": 0, "detail": "the answer names no format level: done"}},
		"usage": {2, "", "usage: sw-block cluster finalize-format --master host:port [--timeout 30s]\n", tr.OutcomeRefused,
			map[string]any{"exit": 2, "reason": "refused_locally", "detail": "usage: sw-block cluster finalize-format --master host:port [--timeout 30s]"}},
		"other exit": {3, "", "boom\n", tr.OutcomeUnknown, map[string]any{"exit": 3, "detail": "boom"}},
	} {
		out, res := finalizeFormatOutcome(c.exit, c.stdout, c.stderr)
		if out != c.want {
			t.Errorf("%s: outcome %s, want %s (%v)", name, out, c.want, res)
			continue
		}
		if c.res != nil && !reflect.DeepEqual(res, c.res) {
			t.Errorf("%s: result\n %#v\nwant\n %#v", name, res, c.res)
		}
	}
}

// The retire's answers (product #933, cmd/sw-block/cluster_format.go
// runClusterRetireHost; core/host/master/format_gate.go RetireHost): ok only
// when the answer names this server; every "retire refused: " answer is
// refused (the master refuses before it removes anything), the one for a
// host that holds work with its volumes; anything else unknown. Red
// controls: an ok naming another host is unknown; an exit 1 that is not a
// retire refusal is unknown.
func TestRetireHostOutcomeMapsTheProductsAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		exit           int
		stdout, stderr string
		want           string
		res            map[string]any
	}{
		"retired":        {0, "host b-v1 retired\n", "", tr.OutcomeOK, map[string]any{"exit": 0}},
		"another host":   {0, "host b-v2 retired\n", "", tr.OutcomeUnknown, map[string]any{"exit": 0, "detail": "the answer does not name b-v1: host b-v2 retired"}},
		"holds work":     {1, "", "sw-block: cluster retire-host: retire refused: host \"b-v1\" holds a lease or an assignment for volumes v1; move them first\n", tr.OutcomeRefused, map[string]any{"exit": 1, "reason": "holds_work", "volumes": []string{"v1"}, "detail": "retire refused: host \"b-v1\" holds a lease or an assignment for volumes v1; move them first"}},
		"not registered": {1, "", "sw-block: cluster retire-host: retire refused: host \"b-v1\" is not registered\n", tr.OutcomeRefused, map[string]any{"exit": 1, "reason": "refused", "detail": "retire refused: host \"b-v1\" is not registered"}},
		"unreachable":    {1, "", "sw-block: cluster retire-host: dial m:1: refused\n", tr.OutcomeUnknown, map[string]any{"exit": 1, "detail": "sw-block: cluster retire-host: dial m:1: refused"}},
		"usage":          {2, "", "usage: x\n", tr.OutcomeRefused, map[string]any{"exit": 2, "reason": "refused_locally", "detail": "usage: x"}},
	} {
		out, res := retireHostOutcome("b-v1", c.exit, c.stdout, c.stderr)
		if out != c.want || !reflect.DeepEqual(res, c.res) {
			t.Errorf("%s: %s %#v, want %s %#v", name, out, res, c.want, c.res)
		}
	}
}
