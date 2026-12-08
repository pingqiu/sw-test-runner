package v3block

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

func holderExitJSON(wall int64) string {
	return "present\n" + fmt.Sprintf(`{"version":1,"code":75,"reason":"lease_expired","facts":{"pid":4242,"volume_id":"v1"},"decided_at":%q}`,
		time.Unix(0, wall).UTC().Format(time.RFC3339Nano))
}

func TestExitRecordRequiresTheSameIncarnation(t *testing.T) {
	const first = int64(1_999_999_900_000_000_000)
	good := holderExitJSON(first + int64(time.Second))
	for _, tc := range []struct {
		name, baseline, record, state string
		witnessStart                  string
	}{
		{name: "new record", baseline: "missing", record: good, state: "proven", witnessStart: "100"},
		{name: "different incarnation", baseline: "missing", record: good, state: "unproven", witnessStart: "99"},
		{name: "reused PID with an unchanged record", baseline: good, record: good, state: "contradictory", witnessStart: "100"},
		{name: "older decision", baseline: "missing", record: holderExitJSON(first - 1), state: "contradictory", witnessStart: "100"},
		{name: "future decision", baseline: "missing", record: holderExitJSON(first + int64(3*time.Second)), state: "contradictory", witnessStart: "100"},
		{name: "file says missing", baseline: "missing", record: "present\nmissing", state: "contradictory", witnessStart: "100"},
		{name: "no record", baseline: "missing", record: "missing", state: "missing", witnessStart: "100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &opVolume{Name: "v1", PID: "4242", PIDStart: "100",
				ExitWitness: &holderExitWitness{PID: "4242", PIDStart: tc.witnessStart, FirstWall: first, Baseline: exitRecordFingerprint(tc.baseline)}}
			r := incarnationLastExit(tc.record, v, 75, first+int64(2*time.Second))
			if r["reason_state"] != tc.state || (r["reason"] != nil) != (tc.state == "proven") {
				t.Fatalf("result: %+v", r)
			}
			if tc.state == "proven" && r["last_exit"].(map[string]any)["pid_start"] != "100" {
				t.Fatalf("record omitted its incarnation: %+v", r)
			}
		})
	}
}

func TestUnitRestartPublishesOnlyObservedExitBounds(t *testing.T) {
	for _, observed := range []bool{false, true} {
		name := "without live evidence"
		if observed {
			name = "same incarnation was observed live"
		}
		t.Run(name, func(t *testing.T) {
			const wall = int64(1_999_999_900_000_000_000)
			actx, history, env := faultSetup(t)
			exited(t, actx)
			argv := append(slices.Clone(holderArgv), "--durable-root", "/w/vol/a-v1")
			raw, err := json.Marshal(argv)
			if err != nil {
				t.Fatal(err)
			}
			v := vol1(t, actx)
			v.Extra["launch_argv"] = string(raw)
			saveVolume(actx, v)
			node := unitNode(exitAnswer(75, time.Minute)).
				on(lastExitRecordPath(argv), ok(holderExitJSON(wall+int64(time.Second))))
			if observed {
				node.rules[1].answers = []fakeAnswer{
					ok(fmt.Sprintf("start 100\n%d\nmissing\n", wall)), ok("absent\n"),
				}
				if err := env.supervise(t.Context(), actx, node); err != nil {
					t.Fatal(err)
				}
			}
			if err := env.supervise(t.Context(), actx, node); err != nil {
				t.Fatal(err)
			}
			recs := unitRecords(closeRecords(t, actx, history))
			if len(recs) != 1 {
				t.Fatalf("expected one relaunch: %+v", recs)
			}
			r := recs[0].Result
			if r["exit_time_bounded"] != observed {
				t.Fatalf("exit time: %+v", r)
			}
			if !observed {
				if r["exit_ts_lower_ns"] != nil || r["exit_ts_upper_ns"] != nil || r["reason_state"] != "unproven" {
					t.Fatalf("post-wait stamp invented an exit or reason bound: %+v", r)
				}
				return
			}
			lo, okLo := r["exit_ts_lower_ns"].(float64)
			hi, okHi := r["exit_ts_upper_ns"].(float64)
			if !okLo || !okHi || lo > hi || hi > float64(recs[0].MonoNs) || r["reason_state"] != "proven" {
				t.Fatalf("wrong exit evidence: %+v", r)
			}
		})
	}
}
