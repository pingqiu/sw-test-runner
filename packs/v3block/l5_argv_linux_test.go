//go:build linux

package v3block

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
