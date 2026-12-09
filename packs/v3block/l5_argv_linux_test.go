//go:build linux

package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

func TestL5ScenarioLaunchesTheBuildOfRecord(t *testing.T) {
	_, phases := l5Scenario(t)
	fixture := testkit.NewFixture(t)
	stub := filepath.Join(fixture.Dir(), "build.sh")
	record := filepath.Join(fixture.Dir(), "argv")
	work := filepath.Join(fixture.Dir(), "work with space")
	pinned := filepath.Join(fixture.Dir(), "runner source", "scenarios", "v3block", "build-product-clean.sh")
	src := filepath.Join(fixture.Dir(), "product source")
	runner := filepath.Join(fixture.Dir(), "runner source")
	const capture = `set -eu
printf '%s\0' "$PINNED_PRODUCT_BUILD" "$@" > "$RECORD"
mkdir -p "$3"
printf '%s\n' fixture > "$3/product.sha"
`
	if err := os.WriteFile(stub, []byte(capture), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range phases["build"].Actions {
		pin := action.Params["env.PINNED_PRODUCT_BUILD"]
		if pin == "" {
			continue
		}
		runChild(t, fixture, "bash", []string{"-c", action.Params["cmd"]}, []string{
			"BINS=" + stub, "RECORD=" + record, "WORK=" + work, "SRC=" + src, "RUNNER=" + runner,
			"PRE=", "PINNED_PRODUCT_BUILD=" + strings.ReplaceAll(pin, "{{ runner_src }}", runner),
		})
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
		want := []string{pinned, src, runner, filepath.Join(work, "bin"), ""}
		if !slices.Equal(argv, want) {
			t.Fatalf("launched build argv %q, want %q", argv, want)
		}
		return
	}
	t.Fatal("missing pinned build action")
}

func TestL5ScenarioLaunchesMasterWithTheSameStoresAndChunkFlags(t *testing.T) {
	_, phases := l5Scenario(t)
	fixture := testkit.NewFixture(t)
	stub := filepath.Join(fixture.Dir(), "own.sh")
	record := filepath.Join(fixture.Dir(), "argv")
	if err := os.WriteFile(stub, []byte("printf '%s\\0' \"$@\" > \"$RECORD\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, action := range phases["master"].Actions {
		if action.Action != "exec" || !strings.Contains(action.Params["cmd"], "--cluster-spec") {
			continue
		}
		ctx, cancel := testkit.Deadline(t, t.Context(), 5*time.Second)
		defer cancel()
		work := filepath.Join(fixture.Dir(), "state with space")
		if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
			t.Fatal(err)
		}
		child, err := testkit.StartChild(fixture, ctx, time.Second, testkit.Command{
			Name: "bash", Args: []string{"-c", action.Params["cmd"]},
			Env: append(os.Environ(), "OWN="+stub, "RECORD="+record, "WORK="+work, "MP=21003",
				"TOK=owner", "FG=21004", "CP=/l5", "SKEW=20s"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Join(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
		split := slices.Index(argv, "--")
		want := []string{
			work + "/bin/blockmaster", "--listen", "127.0.0.1:21003",
			"--authority-store", work + "/master/authority", "--lifecycle-store", work + "/master/lifecycle",
			"--cluster-spec", work + "/cluster-spec.yaml", "--expected-slots-per-volume", "1",
			"--workspace-rpc", "--workspace-max-clock-skew", "20s", "--chunk-filer", "127.0.0.1:21004", "--chunk-path", "/l5",
		}
		if split < 0 || !slices.Equal(argv[split+1:], want) {
			t.Fatalf("launched argv:\n%q\nwant:\n%q", argv, want)
		}
		return
	}
	t.Fatal("missing blockmaster launch")
}

func TestL5ExitSnapshotsKeepSeparateRecords(t *testing.T) {
	_, phases := l5Scenario(t)
	fixture := testkit.NewFixture(t)
	const relative = "a-v001/v001-373eed9e/.last-exit-bc432d47ed4cd919c82699b1bf936e13.json"
	live := filepath.Join(fixture.Dir(), "vol", relative)
	if err := os.MkdirAll(filepath.Join(fixture.Dir(), "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		if err := os.WriteFile(live, []byte(step), 0o600); err != nil {
			t.Fatal(err)
		}
		action := phases["save-exits-"+step].Actions[0]
		runChild(t, fixture, "bash", []string{"-c", action.Params["cmd"]}, []string{
			"WORK=" + fixture.Dir(), "STEP=" + action.Params["env.STEP"],
		})
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		out := filepath.Join(fixture.Dir(), "log", "last-exit-"+step)
		got, err := os.ReadFile(filepath.Join(out, relative))
		if err != nil || string(got) != step {
			t.Fatalf("snapshot %s: got %q, err %v", step, got, err)
		}
		runChild(t, fixture, "bash", []string{"-c", "cd \"$OUT\" && sha256sum -c SHA256SUMS"}, []string{"OUT=" + out})
	}
}

func TestL5ScenarioWritesSharedRestartEvidence(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	scenario, phases := l5Scenario(t)
	fixture := testkit.NewFixture(t)
	checkers, err := filepath.Abs("../../checkers")
	if err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(fixture.Dir(), "history.jsonl")
	out := filepath.Join(fixture.Dir(), "l5-restart-evidence.json")
	const records = `{"kind":"observe","seq":1,"mono_ns":1,"client":"runner","verb":"run_header","result":{"master_answering_version":1}}
{"kind":"invoke","seq":2,"mono_ns":2,"client":"runner","op":"Env.Kill","verb":"kill","args":{"process":"blockmaster"}}
{"kind":"complete","seq":3,"of":2,"mono_ns":3,"client":"runner","op":"Env.Kill","verb":"kill","outcome":"ok"}
{"kind":"observe","seq":4,"mono_ns":4,"client":"runner","verb":"answer_counts","result":{}}
{"kind":"end","seq":5,"mono_ns":5}
`
	if err := os.WriteFile(history, []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	actions := phases["collect"].Actions
	work := filepath.Join(fixture.Dir(), "work with space")
	if err := os.MkdirAll(filepath.Join(work, "vol"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"holder.log", "holder.log.pid", "holder.log.exit", "durable-store"} {
		if err := os.WriteFile(filepath.Join(work, "vol", name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runChild(t, fixture, "bash", []string{"-c", actions[1].Params["cmd"]}, []string{"WORK=" + work})
	files, err := os.ReadDir(filepath.Join(work, "log", "holders"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || files[0].Name() != "holder.log" || files[1].Name() != "holder.log.exit" || files[2].Name() != "holder.log.pid" {
		t.Fatalf("holder evidence directories: %v", files)
	}
	runChild(t, fixture, "bash", []string{"-c", actions[len(actions)-1].Params["cmd"]}, []string{
		"CHECKERS=" + checkers, "HIST=" + history, "OUT=" + out, "RECOVERY=" + scenario.Env["recovery_deadline_seconds"],
		"REPORT=../../scenarios/v3block/l5-restart-evidence.py", "LIVE=v001",
	})
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Profile      string `json:"profile"`
		Recovery     int    `json:"recovery_deadline_seconds"`
		HistoryError string `json:"history_error"`
		Windows      []struct {
			KillSeq int    `json:"kill_seq"`
			Unknown string `json:"unknown"`
		} `json:"master_windows"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.Profile != "two-restart profile" || report.Recovery != 180 ||
		report.HistoryError != "" || len(report.Windows) != 1 || report.Windows[0].KillSeq != 2 ||
		!strings.Contains(report.Windows[0].Unknown, "no realized_outage observed and master_answering") {
		t.Fatalf("missing probe pair did not produce the shared diagnostic: %s", raw)
	}
}

func TestL5UnjoinedWorkerPreservesTheFixture(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("stuck=%t", stuck), func(t *testing.T) {
			scenario, phases := l5Scenario(t)
			scenario.Phases = []tr.Phase{phases["teardown"], phases["collect"]}
			fixture := testkit.NewFixture(t)
			scenario.Env["work"] = fixture.Dir()
			actx, history := genRunCtx(t)
			defer closeRecords(t, actx, history)
			actx.Vars = scenario.Env
			actx.Vars["workers_settled"] = "settled"
			actx.Vars["probes_join"], actx.Vars["sampler_join"] = "123", "123"
			key := bgKey{actx.History, "probes"}
			run := &bgRun{action: "probes", cancel: func() {}, done: make(chan struct{}), out: map[string]string{"value": "1"}}
			if !stuck {
				close(run.done)
			}
			bgMu.Lock()
			bgRuns[key] = run
			bgMu.Unlock()
			t.Cleanup(func() {
				bgMu.Lock()
				delete(bgRuns, key)
				bgMu.Unlock()
			})
			registry := tr.NewRegistry()
			var stops, destructive, finalized int
			registry.RegisterFunc("v3_background", tr.TierBlock, func(ctx context.Context, a *tr.ActionContext, action tr.Action) (map[string]string, error) {
				if action.Params["mode"] == "stop" {
					stops++
				}
				if stuck && action.Params["mode"] == "stop" && action.Params["name"] == "probes" {
					past, cancel := context.WithCancel(ctx)
					cancel()
					return v3Background(past, a, action)
				}
				return v3Background(ctx, a, action)
			})
			registry.RegisterFunc("exec", tr.TierBlock, func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
				destructive++
				return nil, nil
			})
			for _, action := range []string{"collect_path", "v3_history_end"} {
				registry.RegisterFunc(action, tr.TierBlock, func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
					finalized++
					return nil, nil
				})
			}
			result := tr.NewEngine(registry, t.Logf).Run(t.Context(), scenario, actx)
			if stops != 2 {
				t.Fatalf("stopped %d workers, want 2", stops)
			}
			if stuck && (result.Status != tr.StatusFail || destructive != 0 || finalized != 0) {
				t.Fatalf("unjoined worker reached teardown or history close: %s, %d, %d", result.Status, destructive, finalized)
			}
			if !stuck && (result.Status != tr.StatusPass || destructive != 3 || finalized != 2) {
				t.Fatalf("settled fixture did not finalize: %s, %d, %d", result.Status, destructive, finalized)
			}
		})
	}
}

func TestL5RecoveryRequiresWritesAndCoverage(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	_, phases := l5Scenario(t)
	collect := phases["collect"].Actions
	checkers, err := filepath.Abs("../../checkers")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, writes, verdict string
		legacy                bool
	}{
		{"both probes recover", "ok", "PASS", false},
		{"healthy with covered write failures", "refused", "FAIL", false},
		{"healthy with no write coverage", "", "UNKNOWN", false},
		{"no header or probes for legacy completion", "ok", "UNKNOWN", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := testkit.NewFixture(t)
			history, out := filepath.Join(fixture.Dir(), "history.jsonl"), filepath.Join(fixture.Dir(), "report.json")
			var records []map[string]any
			add := func(at int64, kind, verb string, body map[string]any) int {
				body["kind"], body["verb"], body["client"] = kind, verb, "runner"
				body["seq"], body["mono_ns"] = len(records)+1, at*int64(time.Second)
				records = append(records, body)
				return len(records)
			}
			note := func(at int64, verb string, res map[string]any) {
				add(at, "observe", verb, map[string]any{"result": res})
			}
			invoke := func(at int64, op, verb, volume string, args map[string]any) int {
				return add(at, "invoke", verb, map[string]any{"op": op, "volume": volume, "args": args})
			}
			done := func(at int64, of int, op, verb, volume, outcome string) {
				add(at, "complete", verb, map[string]any{"of": of, "op": op, "volume": volume, "outcome": outcome})
			}
			if !tc.legacy {
				note(1, "run_header", map[string]any{"master_answering_version": 1})
			}
			note(2, "probe_series", map[string]any{"every_seconds": 10, "volumes": []string{"v001"}})
			note(3, "load_step", map[string]any{"step": "1x", "edge": "start"})
			kill := invoke(4, "Env.Kill", "kill", "", map[string]any{"process": "blockmaster"})
			done(5, kill, "Env.Kill", "kill", "", "ok")
			restart := invoke(20, "Env.Restart", "restart", "", map[string]any{"process": "blockmaster"})
			if !tc.legacy {
				note(30, "master_answering", map[string]any{"process": "blockmaster", "kill_seq": kill, "restart_seq": restart,
					"answering_mono_ns": 30 * int64(time.Second)})
				note(30, "realized_outage", map[string]any{"process": "blockmaster", "kill_seq": kill, "restart_seq": restart,
					"status": "observed", "answering_mono_ns": 30 * int64(time.Second)})
			}
			done(31, restart, "Env.Restart", "restart", "", "ok")
			note(32, "healthy", map[string]any{"healthy": true})
			for at := int64(35); at <= 215; at += 10 {
				for _, probe := range []struct{ verb, outcome string }{{"read", "ok"}, {"write", tc.writes}} {
					if probe.outcome == "" {
						continue
					}
					op := "Block." + probe.verb
					i := invoke(at, op, probe.verb, "v001", map[string]any{"probe": true})
					done(at, i, op, probe.verb, "v001", probe.outcome)
				}
			}
			note(225, "load_step", map[string]any{"step": "1x", "edge": "stop"})
			note(226, "answer_counts", map[string]any{})
			add(227, "end", "", map[string]any{})
			var buf strings.Builder
			for _, record := range records {
				line, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				buf.Write(line)
				buf.WriteByte('\n')
			}
			if err := os.WriteFile(history, []byte(buf.String()), 0600); err != nil {
				t.Fatal(err)
			}
			runChild(t, fixture, "bash", []string{"-c", collect[len(collect)-1].Params["cmd"]}, []string{
				"CHECKERS=" + checkers, "HIST=" + history, "OUT=" + out, "RECOVERY=180",
				"REPORT=../../scenarios/v3block/l5-restart-evidence.py", "LIVE=v001",
			})
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Recovery map[string]struct{ Verdict string }
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if report.Recovery["1x"].Verdict != tc.verdict {
				t.Fatalf("wanted %s for 1x, got %s", tc.verdict, raw)
			}
		})
	}
}
