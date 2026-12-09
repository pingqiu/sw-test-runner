package v3block

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	exitBootA = "272a6827-0da5-4929-861d-9ab56258295b"
	exitBootB = "22698207-2730-4dca-80df-ba4c041fa067"
)

func exitEvidence(boot, payload string) string { return "boot " + boot + "\n" + payload }

var testHolderSHA = strings.Repeat("b", 64)

func holderExitJSON(wall int64) string {
	return "present\n" + fmt.Sprintf(`{"version":1,"code":75,"reason":"lease_expired","facts":{"pid":4242,"volume_id":"v1"},"decided_at":%q}`,
		time.Unix(0, wall).UTC().Format(time.RFC3339Nano))
}

func TestExitRecordLookupFollowsTheLaunchedLayout(t *testing.T) {
	const root = "/w/vol/a-v001"
	const volume = "v001"
	const layout = "373eed9efb9b1eabbedd4aea8b21018b"
	const file = "/.last-exit-bc432d47ed4cd919c82699b1bf936e13.json"
	for _, tc := range []struct {
		name   string
		layout []string
		want   string
	}{
		{"flat", nil, root + file},
		{"layout", []string{"--layout-id", layout}, root + "/v001-373eed9e" + file},
		{"equals syntax", []string{"--layout-id=" + layout}, root + "/v001-373eed9e" + file},
		{"malformed layout", []string{"--layout-id", "../../bad"}, ""},
		{"zero layout", []string{"--layout-id", strings.Repeat("0", 32)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv := append([]string{"blockvolume", "--durable-root", root, "--volume-id", volume}, tc.layout...)
			if got := lastExitFile(argv); got != tc.want {
				t.Fatalf("lookup path %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHolderLivenessSamplesOnlyTheRecordedIncarnation(t *testing.T) {
	for _, tc := range []struct {
		name, boot, answer, state string
		advances                  bool
	}{
		{"same holder", exitBootA, "start 100", procRunning, true},
		{"different boot", exitBootB, "start 100", procUnreadable, false},
		{"recycled PID", exitBootA, "start 101", procGone, false},
		{"gone", exitBootA, "absent", procGone, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actx, history, _ := faultSetup(t)
			v := vol1(t, actx)
			raw, err := json.Marshal(holderArgv)
			if err != nil {
				t.Fatal(err)
			}
			v.Extra["launch_argv"] = string(raw)
			v.ExitWitness = &holderExitWitness{PID: v.PID, PIDStart: v.PIDStart, Boot: exitBootA,
				LiveFrom: 1, Baseline: lastExitSnapshotMissing}
			saveVolume(actx, v)
			node := (&fakeNode{}).on("/proc/4242/stat", ok(exitEvidence(tc.boot, tc.answer)))
			old := opNode
			opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
			t.Cleanup(func() { opNode = old })

			stop := actx.History.Now()
			action := tr.Action{Action: "v3_op_holder_liveness", Node: "host", Params: map[string]string{"volumes": "v1"}}
			if _, err := v3OpHolderLiveness(t.Context(), actx, action); err != nil {
				t.Fatal(err)
			}
			if len(node.calls) != 1 || !strings.HasSuffix(node.calls[0], " process /proc/4242/stat 100 ''") {
				t.Fatalf("expected exactly one local identity lookup, got %q", node.calls)
			}
			updated := vol1(t, actx).ExitWitness.LiveFrom
			if (tc.advances && updated < stop) || (!tc.advances && updated != 1) {
				t.Fatalf("live lower bound = %d, stop = %d, advances = %t", updated, stop, tc.advances)
			}
			recs := closeRecords(t, actx, history)
			if len(recs) != 1 || recs[0].Verb != "holder_liveness" || recs[0].Result["state"] != tc.state {
				t.Fatalf("holder observations: %+v", recs)
			}
		})
	}
}

func TestExitRecordRequiresTheSameIncarnation(t *testing.T) {
	const first = int64(1_999_999_900_000_000_000)
	good := holderExitJSON(first + int64(time.Second))
	t.Run("absent configuration is not evidence of a missing file", func(t *testing.T) {
		r := readIncarnationLastExit(t.Context(), &fakeNode{}, &opVolume{}, nil, 75, first, exitBootA, testHolderSHA, nil)
		if r["reason_state"] != "unproven" {
			t.Fatalf("result: %+v", r)
		}
	})
	for _, tc := range []struct {
		name, baseline, record, state string
		witnessStart                  string
		status                        int
	}{
		{name: "new record", baseline: "missing", record: good, state: "proven", witnessStart: "100"},
		{name: "different incarnation", baseline: "missing", record: good, state: "unproven", witnessStart: "99"},
		{name: "reused PID with an unchanged record", baseline: good, record: good, state: "contradictory", witnessStart: "100"},
		{name: "older decision", baseline: "missing", record: holderExitJSON(first - 1), state: "contradictory", witnessStart: "100"},
		{name: "future decision", baseline: "missing", record: holderExitJSON(first + int64(3*time.Second)), state: "contradictory", witnessStart: "100"},
		{name: "file says missing", baseline: "missing", record: "present\nmissing", state: "contradictory", witnessStart: "100"},
		{name: "another holder PID", baseline: "missing", record: strings.Replace(good, `"pid":4242`, `"pid":1111`, 1), state: "contradictory", witnessStart: "100"},
		{name: "wrapper status disagrees", baseline: "missing", record: good, status: 78, state: "contradictory", witnessStart: "100"},
		{name: "unregistered reason", baseline: "missing", record: strings.Replace(good, "lease_expired", "invented", 1), state: "contradictory", witnessStart: "100"},
		{name: "registered in a different class", baseline: "missing", record: strings.Replace(good, `"code":75`, `"code":78`, 1), status: 78, state: "contradictory", witnessStart: "100"},
		{name: "no record", baseline: "missing", record: "missing", state: "missing", witnessStart: "100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &opVolume{Name: "v1", PID: "4242", PIDStart: "100",
				ExitWitness: &holderExitWitness{PID: "4242", PIDStart: tc.witnessStart, Boot: exitBootA, ExecutableSHA256: testHolderSHA, FirstWall: first, Baseline: exitRecordFingerprint(tc.baseline)}}
			status := tc.status
			if status == 0 {
				status = 75
			}
			r := incarnationLastExit(tc.record, v, status, first+int64(2*time.Second), exitBootA, testHolderSHA,
				func() map[string]int { return map[string]int{"lease_expired": 75} })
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
	for _, tc := range []struct {
		name, liveBoot, liveDigest string
		bounded, proven, receipt   bool
	}{
		{"without live evidence", "", "", false, false, true},
		{"matching recorded executable", exitBootA, testHolderSHA, true, true, true},
		{"same PID and start ticks on a different boot", exitBootB, testHolderSHA, false, false, true},
		{"executable unreadable", exitBootA, "", true, false, true},
		{"executable digest mismatches record", exitBootA, strings.Repeat("a", 64), true, false, true},
		{"no build receipt", exitBootA, testHolderSHA, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const wall = int64(1_999_999_900_000_000_000)
			actx, history, env := faultSetup(t)
			actx.Vars["product_src"] = "/src"
			policy, err := parseUnit(testUnit)
			if err != nil {
				t.Fatal(err)
			}
			policy.Commit = productSHA
			policyJSON, err := json.Marshal(policy)
			if err != nil {
				t.Fatal(err)
			}
			actx.Vars[unitPolicyVar] = string(policyJSON)
			receipt, err := json.Marshal(recordedProductBuild{Commit: productSHA, GoEnv: pinnedProductGoEnv,
				SHA256: map[string]string{"blockvolume": testHolderSHA}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.receipt {
				actx.Vars[productBuildState] = string(receipt)
			}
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
				on(lastExitFile(argv), ok(exitEvidence(exitBootA, holderExitJSON(wall+int64(time.Second))))).
				on(productSHA+":./cmd/blockvolume/last_exit.go", ok(`package main; var holderExitReasons = map[string]int{"lease_expired":75}`))
			node.rules[1].answers = []fakeAnswer{ok(exitEvidence(exitBootA, "absent\n"))}
			if tc.liveBoot != "" {
				node.rules[1].answers = []fakeAnswer{
					ok(exitEvidence(tc.liveBoot, fmt.Sprintf("start 100\n%d\nsha256 %s\nmissing\n", wall, tc.liveDigest))),
					ok(exitEvidence(exitBootA, "absent\n")),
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
			if readsTheLog(node) {
				t.Fatal("the holder's log was read")
			}
			r := recs[0].Result
			if r["exit_time_bounded"] != tc.bounded {
				t.Fatalf("exit time: %+v", r)
			}
			if !tc.bounded {
				if r["exit_ts_lower_ns"] != nil || r["exit_ts_upper_ns"] != nil || r["reason_state"] != "unproven" {
					t.Fatalf("post-wait stamp invented an exit or reason bound: %+v", r)
				}
				return
			}
			lo, okLo := r["exit_ts_lower_ns"].(float64)
			hi, okHi := r["exit_ts_upper_ns"].(float64)
			reason := "unproven"
			if tc.proven {
				reason = "proven"
			}
			if !okLo || !okHi || lo > hi || hi > float64(recs[0].MonoNs) || r["reason_state"] != reason {
				t.Fatalf("wrong exit evidence: %+v", r)
			}
		})
	}
}

func TestRunHeaderDeclaresMasterAnsweringWithoutProbeRecords(t *testing.T) {
	actx, history := genRunCtx(t)
	if _, err := v3RunHeader(t.Context(), actx, tr.Action{Params: map[string]string{
		"product_loop_interval": "",
	}}); err != nil {
		t.Fatal(err)
	}
	observations := closeRecords(t, actx, history)
	if len(observations) != 1 || observations[0].Verb != "run_header" ||
		observations[0].Result["master_answering_version"] != float64(1) {
		t.Fatalf("expected only the header with master_answering_version=1, got %+v", observations)
	}
}
